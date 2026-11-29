package web

// The dashboard (M15 follow-up): the home screen after sign-in.
//
// Five rules shape this file:
//
//  1. **Every figure is the store's, not a second sum.** The unpaid list, the 30-day
//     window, the recent payments and the upcoming recurring dates all come from
//     internal/store/dashboard.go, which reuses the readers the detail screens use. A
//     dashboard that computes its own totals is a dashboard that will one day disagree
//     with the invoice it links to.
//  2. **A section that fails to load says so; it does not empty itself.** An empty list
//     and an unreadable one are indistinguishable to a reader, and on this page the
//     difference between "nothing overdue" and "we could not read your invoices" is the
//     difference between calm and a missed payment. So a read error is kept and
//     rendered as a warning beside that section.
//  3. **The clock is passed in, not read here.** The 30-day window and "overdue" are
//     both functions of now; a test moves it.
//  4. **The customer search is a GET.** It reads. It returns suggestions only — no
//     state changes, no CSRF, nothing to POST.
//  5. **Nothing here counts personal bank lines** (ADR-010): this page is invoices,
//     payments, expenses and recurring templates. Matching is not reconciliation and
//     the dashboard is not a nag.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// dashboardPage is the model for home.html.
type dashboardPage struct {
	page
	// Greeting is the heading: "Dashboard" plus the business's own name, so the page
	// reads as the owner's screen rather than a generic one.
	Business string
	// Today and Window label the figures: a number with no period beside it is not a
	// figure anybody can use.
	Today  string
	Window string
	// Money is the 30-day window.
	Money store.DashboardMoney
	// Unpaid is the unpaid list plus its totals.
	Unpaid store.DashboardUnpaid
	// Recent are the window's payments, newest first.
	Recent []store.RecentPayment
	// Upcoming are the active recurring templates' next runs, soonest first.
	Upcoming []store.UpcomingRecurring
	// UnpaidLimit is repeated for the template's "showing N of M" line.
	UnpaidLimit int
	// NewInvoiceHref carries today's date into the editor so the new invoice defaults to
	// the day it was started.
	NewInvoiceHref string
	// Money, Recent, Upcoming and Unpaid each carry their own error, so one failed read
	// costs one section rather than the page.
	MoneyErr    string
	UnpaidErr   string
	RecentErr   string
	UpcomingErr string
	// Message and Error are the flash after a redirect (a payment recorded, an expense
	// saved).
	Message string
	Error   string
}

// sectionError logs a section's read failure and returns the sentence that section shows.
// A nil error returns "" and the section renders its figures.
func sectionError(ctx context.Context, s *Server, err error, section string) string {
	if err == nil {
		return ""
	}
	s.logger.ErrorContext(ctx, "dashboard section failed", "section", section, "err", err)
	return "Could not read " + section + " just now. The figure is missing, not zero."
}

// handleHome renders the dashboard.
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := time.Now()
	window := store.LastDays(now, store.DashboardWindowDays)

	model := dashboardPage{
		page:           s.shell(r, "Dashboard"),
		Business:       s.cfg.BusinessName,
		Today:          now.In(invoice.Location()).Format("2 Jan 2006"),
		Window:         window.String(),
		NewInvoiceHref: "/invoices/new",
	}

	// One read for the whole page, against one "now" (the store derives overdue from it,
	// not from the wall clock). The read returns per-section errors rather than one error:
	// a fault in the recurring templates must not blank the unpaid list, and a section that
	// failed says so instead of looking empty (F11a.6).
	dash := store.ReadDashboard(ctx, s.st.DB(), now, s.cfg.GSTRegistered)
	model.Money = dash.Money
	model.Unpaid = dash.Unpaid
	model.Recent = dash.Recent
	model.Upcoming = dash.Upcoming
	model.UnpaidLimit = dash.UnpaidLimit
	model.MoneyErr = sectionError(ctx, s, dash.MoneyErr, "the last 30 days")
	model.UnpaidErr = sectionError(ctx, s, dash.UnpaidErr, "unpaid invoices")
	model.RecentErr = sectionError(ctx, s, dash.RecentErr, "recent payments")
	model.UpcomingErr = sectionError(ctx, s, dash.UpcomingErr, "upcoming invoices")

	switch r.URL.Query().Get("msg") {
	case "payment":
		model.Message = "Payment recorded. The invoice's balance has been recalculated."
	}
	s.renderPage(w, r, "home.html", http.StatusOK, model)
}

// customerSuggestion is one row of the dashboard search result.
type customerSuggestion struct {
	ID     int64
	Name   string
	Email  string
	Phone  string
	Unpaid string
}

// searchSuggestions is the HTMX target's model.
type searchSuggestions struct {
	Query         string
	Suggestions   []customerSuggestion
	TooShort      bool
	SearchRefused string
}

// handleCustomerSearch is the dashboard's customer search bar (a GET; it only reads).
//
// The response is one partial and one partial only: the HTMX swap targets
// #customer-search-results, and a full-page render is not available from this URL
// because there is nothing on it that a page would want.
//
// A one-character query returns nothing on purpose. A search that fires on every
// keystroke against a table of every customer is a search whose results arrive in the
// wrong order; two characters is enough to narrow, and the empty state says so rather
// than looking broken.
func (s *Server) handleCustomerSearch(w http.ResponseWriter, r *http.Request) {
	const minQueryLen = 2
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	model := searchSuggestions{Query: query}

	// Counted in runes, not bytes: "é" is one character to the person who typed it and two
	// bytes to len(), so a byte count let a single letter through the minimum and told a
	// 67-emoji query it was over the limit before the real bound was reached.
	if utf8.RuneCountInString(query) < minQueryLen {
		model.TooShort = query != ""
		s.renderPartial(w, r, "customer_suggestions", model)
		return
	}

	rows, err := store.SearchCustomersForDashboard(r.Context(), s.st.DB(), query, 6, s.cfg.GSTRegistered)
	if err != nil {
		// A refused search (too long) is a filter problem rather than a 500, the same
		// way /customers handles it: show the message, not an error page.
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			model.SearchRefused = ve.Message
			s.renderPartial(w, r, "customer_suggestions", model)
			return
		}
		s.logger.ErrorContext(r.Context(), "customer search", "err", err)
		// A failed search renders as a failure, not as "no customers": those are
		// different answers and the second one is wrong.
		model.SearchRefused = "Could not search just now. Try again, or use the Customers page."
		s.renderPartial(w, r, "customer_suggestions", model)
		return
	}

	for _, c := range rows {
		row := customerSuggestion{ID: c.ID, Name: c.Name, Email: c.Email, Phone: c.Phone}
		if c.Unpaid.IsPositive() {
			row.Unpaid = c.Unpaid.Format() + " owing"
		}
		model.Suggestions = append(model.Suggestions, row)
	}
	s.renderPartial(w, r, "customer_suggestions", model)
}
