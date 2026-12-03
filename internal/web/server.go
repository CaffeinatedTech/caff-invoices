// Package web is the HTTP layer: routing, middleware and handlers.
package web

import (
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/auth"
	"github.com/CaffeinatedTech/caff-invoices/internal/health"
	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/mail"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
	webassets "github.com/CaffeinatedTech/caff-invoices/web"
)

// Config is what the HTTP layer needs from the validated process
// configuration. It is a narrow struct rather than config.Config so this
// package cannot reach settings it has no business reading.
type Config struct {
	// BaseURL is the public origin, e.g. https://invoices.example.com. It
	// decides whether cookies are Secure (and __Host- prefixed), whether HSTS is
	// sent, and which Origin a login POST must come from.
	BaseURL string
	// Version is rendered in the page footer.
	Version string
	// TrustProxy gates X-Forwarded-* for rate limiting (S8).
	TrustProxy bool
	// BusinessName labels the TOTP URI and the shell.
	BusinessName string
	// Turnstile is the optional bot mitigation. Empty means off.
	Turnstile struct {
		SiteKey string
		Secret  string
	}
	// SessionAbsolute is how long a session can live at all; it sizes the cookie.
	SessionAbsolute time.Duration
	// GSTRegistered controls the invoice document's GST arithmetic and heading
	// (F5a). It is configuration rather than a constant because the business may
	// register later, and both modes must keep working (F5a.4).
	GSTRegistered bool
	// InvoiceTemplate is the number template CAFF_INVOICE_TEMPLATE sets; it is
	// shown on the issue confirmation so the previewed number is the real format.
	InvoiceTemplate string
	// Business is the identity printed on invoices, used by the PDF (M6) and by
	// the issue confirmation's preview.
	Business BusinessIdentity
	// DataDir is where quarantined statement files and other on-disk state live
	// (F7.9, ADR-011). Empty means the process has no data directory, and a refused
	// statement import then simply cannot keep its file.
	DataDir string
}

// BusinessIdentity is the seller's details as the invoice documents them.
type BusinessIdentity struct {
	Name    string
	ABN     string
	Address string
	Email   string
	Phone   string
	// Bank details are the payment instructions printed on the document and in
	// the email body (F9.4, F10.5).
	BSB         string
	AccountNo   string
	AccountName string
	PayID       string
}

// Server holds the dependencies the handlers need.
type Server struct {
	cfg     Config
	logger  *slog.Logger
	checker health.Checker
	render  *webassets.Renderer
	auth    *auth.Service
	// st is the encrypted store. Handlers call the typed store helpers with
	// st.DB() rather than writing SQL here, so every query in the app lives in one
	// package (AGENTS.md: one package per aggregate, handwritten SQL, no ORM).
	st        *store.Store
	sessions  sessionTTLs
	turnstile turnstileClient
	// pending holds half-finished TOTP enrolments (see pending.go).
	pending pendingStore
	// allocator hands out invoice numbers. It is built once at startup and shared,
	// because it remembers every number this process has issued (F4.8).
	allocator *invoice.Allocator
	// sender queues invoice email (M7). It is nil when the process has no mail
	// configured, and the invoice screen says so rather than offering a dead button.
	sender *mail.Sender
	// mailer is the seam the handlers use for queueing, so a test can drive the panel
	// without an SMTP server. It is the same object as sender in production.
	mailer  mailer
	handler http.Handler
}

// sessionTTLs is what the cookie sizing and the auth service agree on.
type sessionTTLs struct {
	Idle     time.Duration
	Absolute time.Duration
}

// Deps is everything New needs. It is a struct rather than a long argument list so
// a future dependency is added in one place.
type Deps struct {
	Config  Config
	Logger  *slog.Logger
	Checker health.Checker
	// Auth is the authentication service. Nil is refused: a server without auth
	// would have to skip the gate, and a gate that can be absent is not a gate.
	Auth *auth.Service
	// Store is the open encrypted database.
	Store *store.Store
	// SessionIdle and SessionAbsolute mirror the auth service's TTLs so the cookies
	// and the rows agree.
	SessionIdle     time.Duration
	SessionAbsolute time.Duration
	// Turnstile is optional; nil disables the check.
	Turnstile turnstileClient
	// Sequencer is the invoice-number source (ADR-007). It is injected so the
	// allocator is built here rather than the web package reaching for SQL.
	Sequencer invoice.Sequencer
	// Sender queues invoice email (M7). Nil means mail is not configured in this
	// process: the invoice screen shows the SMTP preflight warning and refuses to
	// queue, rather than failing at a click.
	Sender *mail.Sender
}

// New builds a Server and its routing table.
func New(deps Deps) (*Server, error) {
	renderer, err := webassets.NewRenderer()
	if err != nil {
		return nil, err
	}
	staticFS, err := webassets.Static()
	if err != nil {
		return nil, err
	}
	if deps.Auth == nil {
		return nil, errNoAuth
	}
	if deps.Store == nil {
		return nil, errNoStore
	}
	// A server without a number source could render every screen except the one
	// that issues a document, and would fail in front of a customer at that point.
	if deps.Sequencer == nil {
		return nil, errNoSequencer
	}
	tmpl := deps.Config.InvoiceTemplate
	if tmpl == "" {
		tmpl = invoice.NumberLayout
	}
	alloc, err := invoice.NewAllocator(deps.Sequencer, tmpl)
	if err != nil {
		return nil, err
	}

	s := &Server{
		cfg:       deps.Config,
		logger:    deps.Logger,
		checker:   deps.Checker,
		render:    renderer,
		auth:      deps.Auth,
		st:        deps.Store,
		sessions:  sessionTTLs{Idle: deps.SessionIdle, Absolute: deps.SessionAbsolute},
		turnstile: deps.Turnstile,
	}
	s.allocator = alloc
	s.sender = deps.Sender
	if deps.Sender != nil {
		s.mailer = deps.Sender
	}
	s.handler = s.routes(staticFS)
	return s, nil
}

// errNoAuth and errNoStore are returned by New when it is asked to build a server
// without the thing that makes it safe: a server without an auth service would
// skip the gate, and one without a store cannot answer anything.
var (
	errNoAuth      = errors.New("web: New needs an auth service; a server without one would skip the authentication gate")
	errNoStore     = errors.New("web: New needs an open store")
	errNoSequencer = errors.New("web: New needs an invoice-number sequencer; without one no invoice could ever be issued")
)

// Handler returns the fully wrapped handler, ready for http.Server.
//
// Order, outside in:
//
//	securityHeaders → requestID → requestLogger → recoverPanic → auth → routes
//
// auth is inside the logger so a refused request is still logged, and inside
// recoverPanic so a panic in the gate is a 500 rather than a dropped connection.
func (s *Server) Handler() http.Handler {
	return middlewareChain(s.handler, s.cfg, s.logger)
}

// routes builds the mux. Every route here goes through authMiddleware; which of
// them are public is decided by publicRoutes in authmw.go and nowhere else.
func (s *Server) routes(staticFS fs.FS) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /manifest.webmanifest", s.handleManifest)

	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.handleLogin)
	mux.HandleFunc("POST /logout", s.handleLogout)

	mux.HandleFunc("GET /{$}", s.handleHome)
	// The dashboard's customer search. A GET because it only reads, and a partial because
	// it is an HTMX swap target: there is no full page at this URL to want.
	mux.HandleFunc("GET /search/customers", s.handleCustomerSearch)

	mux.HandleFunc("GET /customers", s.handleCustomersList)
	mux.HandleFunc("GET /customers/new", s.handleCustomerNew)
	mux.HandleFunc("POST /customers", s.handleCustomerCreate)
	mux.HandleFunc("GET /customers/{id}", s.handleCustomerDetail)
	mux.HandleFunc("GET /customers/{id}/edit", s.handleCustomerEdit)
	mux.HandleFunc("POST /customers/{id}", s.handleCustomerUpdate)
	mux.HandleFunc("POST /customers/{id}/archive", s.handleCustomerArchive)
	mux.HandleFunc("POST /customers/{id}/restore", s.handleCustomerRestore)
	mux.HandleFunc("POST /customers/{id}/delete", s.handleCustomerDelete)

	mux.HandleFunc("GET /vendors", s.handleVendorsList)
	mux.HandleFunc("GET /vendors/new", s.handleVendorNew)
	mux.HandleFunc("POST /vendors", s.handleVendorCreate)
	mux.HandleFunc("GET /vendors/{id}/edit", s.handleVendorEdit)
	mux.HandleFunc("POST /vendors/{id}", s.handleVendorUpdate)
	mux.HandleFunc("POST /vendors/{id}/archive", s.handleVendorArchive)
	mux.HandleFunc("POST /vendors/{id}/restore", s.handleVendorRestore)
	mux.HandleFunc("POST /vendors/{id}/delete", s.handleVendorDelete)

	// The item catalogue (M15, F3a). Managing one changes what the invoice picker offers, so
	// every write is a POST behind CSRF; the two read screens are GETs.
	mux.HandleFunc("GET /items", s.handleItemsList)
	mux.HandleFunc("GET /items/new", s.handleItemNew)
	mux.HandleFunc("POST /items", s.handleItemCreate)
	mux.HandleFunc("GET /items/{id}/edit", s.handleItemEdit)
	mux.HandleFunc("POST /items/{id}", s.handleItemUpdate)
	mux.HandleFunc("POST /items/{id}/archive", s.handleItemArchive)
	mux.HandleFunc("POST /items/{id}/restore", s.handleItemRestore)
	mux.HandleFunc("POST /items/{id}/delete", s.handleItemDelete)

	mux.HandleFunc("GET /invoices", s.handleInvoicesList)
	mux.HandleFunc("GET /invoices/new", s.handleInvoiceNew)
	mux.HandleFunc("POST /invoices", s.handleInvoiceCreate)
	mux.HandleFunc("GET /invoices/{id}", s.handleInvoiceDetail)
	mux.HandleFunc("GET /invoices/{id}/edit", s.handleInvoiceEdit)
	mux.HandleFunc("POST /invoices/{id}", s.handleInvoiceUpdate)
	mux.HandleFunc("POST /invoices/{id}/issue", s.handleInvoiceIssue)
	mux.HandleFunc("POST /invoices/{id}/void", s.handleInvoiceVoid)
	mux.HandleFunc("POST /invoices/{id}/delete", s.handleInvoiceDeleteDraft)
	// The stored PDF (M6, F9.1): a GET because it changes nothing, and a download
	// rather than a render so it serves the bytes that were emailed.
	mux.HandleFunc("GET /invoices/{id}/document.pdf", s.handleInvoiceDocumentDownload)
	// Re-render appends a new generator version (F9.1), so it writes and is a POST.
	mux.HandleFunc("POST /invoices/{id}/document", s.handleInvoiceRerender)
	// Email (M7, F10). Queueing is a POST (it causes an outward action); the preview is
	// a GET because it builds a message and sends nothing.
	mux.HandleFunc("POST /invoices/{id}/email", s.handleInvoiceEmail)
	mux.HandleFunc("GET /invoices/{id}/email/preview", s.handleInvoiceEmailPreview)
	mux.HandleFunc("POST /invoices/totals", s.handleInvoiceTotals)
	// Adding a catalogue item from inside the editor (M15). It creates an item and returns
	// the editor with the row filled in; it never creates an invoice, so an abandoned page
	// leaves nothing behind.
	mux.HandleFunc("POST /invoices/item", s.handleInvoiceAddItem)
	// Payments (M8, F5). Recording one is a POST because it writes a row that changes
	// what the customer owes; deleting one is a POST because it changes a balance
	// (F5.5) and an audit row is written with it.
	mux.HandleFunc("POST /invoices/{id}/payments", s.handleInvoicePayment)
	mux.HandleFunc("POST /payments/{id}/delete", s.handlePaymentDelete)
	mux.HandleFunc("GET /payments", s.handlePaymentsList)

	// Bank statements (M9, F7). Uploading is a POST because it writes rows and
	// deletes a file; the matching list is a GET because it changes nothing.
	mux.HandleFunc("GET /statements", s.handleStatements)
	mux.HandleFunc("POST /statements/upload", s.handleStatementUpload)
	mux.HandleFunc("POST /statements/quarantine/discard", s.handleStatementDiscard)
	mux.HandleFunc("GET /statements/match", s.handleMatch)
	mux.HandleFunc("POST /statements/match/business", s.handleMarkBusiness)
	mux.HandleFunc("POST /statements/match/payment", s.handleMatchPayment)
	mux.HandleFunc("POST /statements/match/unmatch", s.handleUnmatch)
	mux.HandleFunc("GET /statements/accounts", s.handleBankAccounts)
	mux.HandleFunc("POST /statements/accounts", s.handleBankAccountCreate)

	// Expenses (M10, F6). The receipt download is a GET because it reads; everything
	// that writes is a POST behind CSRF. `from_transaction` on the new form is how
	// F7.6.2's one-action create-and-match flow starts.
	mux.HandleFunc("GET /expenses", s.handleExpenses)
	mux.HandleFunc("GET /expenses/new", s.handleExpenseNew)
	mux.HandleFunc("POST /expenses", s.handleExpenseCreate)
	mux.HandleFunc("GET /receipts/{key}", s.handleExpenseReceipt)
	mux.HandleFunc("GET /expenses/{id}/edit", s.handleExpenseEdit)
	mux.HandleFunc("POST /expenses/{id}", s.handleExpenseUpdate)
	mux.HandleFunc("POST /expenses/{id}/delete", s.handleExpenseDelete)

	// Recurring invoices (M12, F11). Managing a template changes whether money will be asked
	// for, so every write is a POST behind CSRF; only the list and form are GETs.
	mux.HandleFunc("GET /recurring", s.handleRecurringList)
	mux.HandleFunc("GET /recurring/new", s.handleRecurringNew)
	mux.HandleFunc("POST /recurring", s.handleRecurringCreate)
	mux.HandleFunc("GET /recurring/{id}/edit", s.handleRecurringEdit)
	mux.HandleFunc("POST /recurring/{id}", s.handleRecurringUpdate)
	mux.HandleFunc("POST /recurring/{id}/toggle", s.handleRecurringToggle)
	// The template form's line editor (M15): adding or removing a row without saving. A POST
	// because it carries the lines, and CSRF-checked like every other unsafe method.
	mux.HandleFunc("POST /recurring/lines", s.handleRecurringTotals)

	// Reports (M11, F8). Both are GETs: the P&L reads, and the CSV is the same figures
	// rendered a second way (F8.5), not a different calculation.
	mux.HandleFunc("GET /reports", s.handleReports)
	mux.HandleFunc("GET /reports.csv", s.handleReportsCSV)

	mux.HandleFunc("GET /settings", s.handleSettings)
	mux.HandleFunc("GET /settings/sessions", s.handleSessions)
	mux.HandleFunc("GET /settings/suppressions", s.handleSuppressions)
	mux.HandleFunc("POST /settings/suppressions", s.handleSuppressionAdd)
	mux.HandleFunc("POST /settings/suppressions/{id}/clear", s.handleSuppressionClear)
	mux.HandleFunc("POST /settings/sessions/{id}/revoke", s.handleRevokeSession)
	mux.HandleFunc("POST /settings/theme", s.handleSetTheme)
	mux.HandleFunc("POST /settings/password", s.handleChangePassword)
	mux.HandleFunc("POST /settings/2fa/enable", s.handleEnable2FA)
	mux.HandleFunc("POST /settings/2fa/confirm", s.handleConfirm2FA)
	mux.HandleFunc("POST /settings/2fa/disable", s.handleDisable2FA)

	mux.HandleFunc("GET /static/{name}", staticHandler(staticFS))
	return s.authMiddleware(mux)
}

// staticHandler serves one file from the embedded static directory.
//
// It replaces http.FileServerFS deliberately. That handler serves a generated
// directory index for /static/ (string-built HTML, which S6 wants none of
// anywhere, even for a listing) and will serve anything that happens to be
// embedded. An exact-name handler cannot list, cannot serve a subdirectory, and
// keeps the public asset surface to the files the layout actually references.
func staticHandler(staticFS fs.FS) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		// "{name}" does not match a slash, and these rejections close the remaining shapes: a
		// dot-only name and an escaped separator.
		//
		// This is defence in depth, and honestly so: fs.Sub + Open already refuses ".." and an
		// embedded FS has no separator to traverse, so the M13 review's mutation that reduced
		// this to `name == ""` still passed the direct-handler test. It is kept because it
		// makes the function safe to read on its own and because the next change to Static()
		// (a different fs.FS) might not have the same property — but it is not what stops the
		// traversal today, and the test is there to notice if that ever changes.
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			http.NotFound(w, r)
			return
		}
		f, err := staticFS.Open(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		if st, err := f.Stat(); err != nil || st.IsDir() {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, name, time.Time{}, f.(io.ReadSeeker))
	}
}
