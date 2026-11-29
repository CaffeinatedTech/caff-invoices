package web

// The theme switch (owner request, 2026-11-29). What is proven here, in the order a
// reviewer would try to break it:
//
//   - **the palette is server-rendered**: `data-theme="dark"` is in the served HTML, so
//     there is no flash of the wrong theme and it works with JavaScript off (Q1);
//   - **it survives a request with no session** (the sign-in page), because a browser
//     cannot know a preference it has not been told and the page would otherwise go white
//     mid-login;
//   - **the switch is a guarded write**: POST only, CSRF-checked, allow-listed value, and
//     a bad value is a message rather than a stored string that later becomes CSS;
//   - **it is per account, not per browser**: a second browser sees the same theme, which
//     is the whole reason it is a row rather than localStorage.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CaffeinatedTech/caff-invoices/internal/store"
)

// htmlTheme returns the data-theme attribute value from a rendered page, or "".
//
// It looks in the <html> start tag specifically rather than for the string anywhere on the
// page: the settings template also contains `value="dark"` on an option and (in a comment)
// the words "colour scheme", and a substring search would happily match those and pass a
// broken layout. The first version searched line by line and failed on a page whose tag
// was formatted across lines — the test was wrong, not the code.
func htmlTheme(body string) string {
	i := strings.Index(body, "<html")
	if i < 0 {
		return ""
	}
	tag := body[i:]
	if j := strings.Index(tag, ">"); j >= 0 {
		tag = tag[:j]
	}
	if k := strings.Index(tag, `data-theme="`); k >= 0 {
		rest := tag[k+len(`data-theme="`):]
		if m := strings.Index(rest, `"`); m >= 0 {
			return rest[:m]
		}
	}
	return ""
}

func TestThemeDefaultsToLightInTheServedHTML(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	body := env.dashboardBody(cookies)
	if got := htmlTheme(body); got != "light" {
		t.Errorf("data-theme = %q, want light on a fresh account", got)
	}
	// And nothing in the page reads storage or sets the attribute from script: the
	// palette is the server's answer, which is what makes it flash-free.
	if strings.Contains(body, "localStorage") || strings.Contains(body, "matchMedia") {
		t.Error("the page reads a theme from script; it must come from the server")
	}
}

func TestSettingDarkThemeChangesEveryPage(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	// Save dark through the real form, the way a browser would.
	rec := env.postC("/settings/theme", url.Values{"theme": {"dark"}}, cookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /settings/theme = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Location"); got != "/settings?msg=theme" {
		t.Errorf("Location = %q, want /settings?msg=theme", got)
	}

	// Every screen, not just settings: the attribute is on <html> in the layout, so a page
	// that forgot it would be a layout bug rather than a per-page one.
	for _, path := range []string{"/", "/invoices", "/customers", "/reports", "/expenses", "/settings"} {
		page := env.do(http.MethodGet, path, nil, cookies)
		if page.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, page.Code)
		}
		if got := htmlTheme(page.Body.String()); got != "dark" {
			t.Errorf("GET %s has data-theme=%q, want dark", path, got)
		}
	}

	// The settings page offers the saved value as selected, not the default.
	settings := env.do(http.MethodGet, "/settings", nil, cookies).Body.String()
	if !strings.Contains(settings, `value="dark" selected`) {
		t.Error("the settings select does not show dark as the current choice")
	}
	// The confirmation is a query flag on the redirect target, not a flash cookie: a
	// refresh must not re-show it, which is why this is asserted on that exact URL.
	confirmed := env.do(http.MethodGet, "/settings?msg=theme", nil, cookies).Body.String()
	if !strings.Contains(confirmed, "Appearance saved.") {
		t.Error("the settings page does not confirm the save on the redirect target")
	}
}

// TestThemeAppliesToTheSignInPage is the case a script would get wrong with JavaScript off
// and a media query would get wrong entirely: the owner chose dark, so the password form
// they are about to type into is dark too — with no cookies at all, because there is no
// session on that page and the palette comes from the account row (M15b review F4: this
// used to travel in a hint cookie, which bought nothing since /login already reads the row).
func TestThemeAppliesToTheSignInPage(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	// Before any choice: light.
	before := env.do(http.MethodGet, "/login", nil, nil)
	if before.Code != http.StatusOK {
		t.Fatalf("GET /login = %d", before.Code)
	}
	if got := htmlTheme(before.Body.String()); got != "light" {
		t.Errorf("GET /login before a choice = %q, want light (the default)", got)
	}

	cookies := env.login()
	env.postC("/settings/theme", url.Values{"theme": {"dark"}}, cookies)

	// The sign-in page again, anonymously and carrying nothing: the row decides.
	after := env.do(http.MethodGet, "/login", nil, nil)
	if after.Code != http.StatusOK {
		t.Fatalf("GET /login after choosing dark = %d", after.Code)
	}
	if got := htmlTheme(after.Body.String()); got != "dark" {
		t.Errorf("the sign-in page has data-theme=%q with no cookies, want dark (the account's choice)", got)
	}

	// And signing out does not change it, because nothing about the palette lived in the
	// browser to be cleared. This is the defect the hint-cookie design had and the row
	// design does not: the owner's own sign-in page went light.
	env.do(http.MethodPost, "/logout", url.Values{
		"csrf_token": {env.csrfToken(cookies)},
	}, cookies)
	signedOut := env.do(http.MethodGet, "/login", nil, nil)
	if got := htmlTheme(signedOut.Body.String()); got != "dark" {
		t.Errorf("the sign-in page after signing out = data-theme %q, want dark", got)
	}
}

// TestThemeIsPerAccountNotPerBrowser is the difference between a row and localStorage: a
// second browser with no cookies of its own gets the saved theme once it signs in.
func TestThemeIsPerAccountNotPerBrowser(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	first := env.login()
	env.postC("/settings/theme", url.Values{"theme": {"dark"}}, first)

	// A different browser: its own login, its own cookies.
	second := env.login()
	body := env.do(http.MethodGet, "/", nil, second).Body.String()
	if got := htmlTheme(body); got != "dark" {
		t.Errorf("a second browser sees data-theme=%q, want dark — the preference is stored, not local", got)
	}
}

func TestThemeSwitchIsAGuardedWrite(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	t.Run("POST without a session is refused", func(t *testing.T) {
		rec := env.do(http.MethodPost, "/settings/theme", url.Values{"theme": {"dark"}}, nil)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Fatalf("anonymous POST = %d to %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
		}
		// And nothing changed.
		theme, err := store.ReadTheme(context.Background(), env.store.DB())
		if err != nil {
			t.Fatalf("ReadTheme() error = %v", err)
		}
		if theme != store.ThemeLight {
			t.Errorf("an anonymous POST changed the theme to %q", theme)
		}
	})

	t.Run("POST without a CSRF token is refused", func(t *testing.T) {
		// Deliberately not using postC, which adds the token.
		rec := env.do(http.MethodPost, "/settings/theme", url.Values{"theme": {"dark"}}, cookies)
		if rec.Code == http.StatusSeeOther && rec.Header().Get("Location") == "/settings?msg=theme" {
			t.Fatal("a POST with no CSRF token changed the theme")
		}
		theme, _ := store.ReadTheme(context.Background(), env.store.DB())
		if theme != store.ThemeLight {
			t.Errorf("a token-less POST changed the theme to %q", theme)
		}
	})

	t.Run("GET is not a route that writes", func(t *testing.T) {
		// A GET that changes state is a defect (AGENTS.md § Security rules): a link, a
		// prefetch or a chat client's unfurler must not be able to change a preference.
		rec := env.do(http.MethodGet, "/settings/theme", nil, cookies)
		if rec.Code == http.StatusOK || rec.Code == http.StatusSeeOther {
			t.Errorf("GET /settings/theme = %d, want it not to be a route", rec.Code)
		}
		theme, _ := store.ReadTheme(context.Background(), env.store.DB())
		if theme != store.ThemeLight {
			t.Errorf("a GET changed the theme to %q", theme)
		}
	})

	t.Run("an unknown value is a message, not a stored string", func(t *testing.T) {
		// The value would become a CSS attribute. The store's allow-list is the defence
		// (S9's rule); this proves the handler routes it to a sentence rather than a 500.
		for _, bad := range []string{"sepia", `"><script>alert(1)</script>`, "DARK"} {
			rec := env.postC("/settings/theme", url.Values{"theme": {bad}}, cookies)
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings?err=theme" {
				t.Errorf("POST theme=%q = %d to %q, want 303 to /settings?err=theme",
					bad, rec.Code, rec.Header().Get("Location"))
			}
		}
		theme, _ := store.ReadTheme(context.Background(), env.store.DB())
		if theme != store.ThemeLight {
			t.Errorf("a refused value changed the theme to %q", theme)
		}
		// The page says why rather than showing an internal error.
		page := env.do(http.MethodGet, "/settings?err=theme", nil, cookies).Body.String()
		if !strings.Contains(page, "Choose a colour scheme from the list.") {
			t.Error("the settings page does not explain a refused theme")
		}
	})
}

// TestThemeAttributeIsAllowListed is the defence-in-depth check on the render path: the
// attribute written into <html> must always come from the closed set, because the
// template interpolates it with no escaping beyond html/template's own.
func TestThemeAttributeIsAllowListed(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	// A customer, invoice or settings value cannot influence the attribute; the only route
	// is the stored theme, which the schema constrains. This asserts the observable rule:
	// the served value is one of the two known strings.
	//
	// The login page is fetched without cookies on purpose: with a live session /login
	// redirects to /, so a signed-in request would test the dashboard a second time and
	// never see the page this case is about.
	for _, c := range []struct {
		path    string
		cookies []*http.Cookie
	}{
		{"/", cookies},
		{"/settings", cookies},
		{"/login", nil},
	} {
		rec := env.do(http.MethodGet, c.path, nil, c.cookies)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", c.path, rec.Code)
		}
		if got := htmlTheme(rec.Body.String()); got != "light" && got != "dark" {
			t.Errorf("GET %s served data-theme=%q, which is not in the allow-list", c.path, got)
		}
	}
}
