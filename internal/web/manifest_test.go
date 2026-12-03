package web

// Installability (F12.10). These assert the two things a browser actually checks
// before it offers to install the app — a manifest it can parse, and the icons that
// manifest names — plus the one thing this repo must not silently acquire while
// making it installable: a service worker caching invoice figures.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestManifestIsInstallable is the browser's checklist, asserted from the JSON rather
// than from a string match: a browser parses the manifest, so a test that greps it
// would pass on a file Chrome rejects for a missing field.
func TestManifestIsInstallable(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	rec := env.do(http.MethodGet, "/manifest.webmanifest", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/manifest+json") {
		t.Errorf("Content-Type = %q, want application/manifest+json", ct)
	}

	var m struct {
		Name       string `json:"name"`
		ShortName  string `json:"short_name"`
		StartURL   string `json:"start_url"`
		Scope      string `json:"scope"`
		Display    string `json:"display"`
		ThemeColor string `json:"theme_color"`
		Background string `json:"background_color"`
		Icons      []struct {
			Src   string `json:"src"`
			Type  string `json:"type"`
			Sizes string `json:"sizes"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("the manifest is not valid JSON: %v\n%s", err, rec.Body.String())
	}

	if m.Name == "" || m.ShortName == "" {
		t.Errorf("name = %q, short_name = %q; Chrome will not offer Install without both", m.Name, m.ShortName)
	}
	// "." would resolve against /manifest.webmanifest to "/", which happens to work;
	// an absolute "/" cannot start anywhere else if the manifest ever moves.
	if m.StartURL != "/" {
		t.Errorf("start_url = %q, want /", m.StartURL)
	}
	if m.Scope != "/" {
		t.Errorf("scope = %q, want /", m.Scope)
	}
	if m.Display != "standalone" {
		t.Errorf("display = %q, want standalone", m.Display)
	}

	// The browser's two required sizes, and they must be raster: Chrome refuses an
	// SVG here and iOS ignores it, which is why the repo carries PNGs.
	var sizes []string
	for _, i := range m.Icons {
		sizes = append(sizes, i.Sizes)
		if i.Src == "" {
			t.Errorf("an icon has no src: %+v", i)
		}
		if i.Type != "image/png" {
			t.Errorf("icon %s type = %q, want image/png", i.Src, i.Type)
		}
		// The same-origin rule: a manifest may name a remote icon, but this app's CSP
		// and its no-CDN rule (S7) mean it must not.
		if !strings.HasPrefix(i.Src, "/static/") {
			t.Errorf("icon %s is not served from /static/, so the CSP would block it", i.Src)
		}
	}
	for _, want := range []string{"192x192", "512x512"} {
		if !contains(sizes, want) {
			t.Errorf("icons are %v, missing %s, which is the size a browser installs from", sizes, want)
		}
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// TestManifestIconsAreServed is the other half: a manifest that names a 404 installs
// as a blank icon. It fetches each icon through the server, not through the FS, so a
// missing entry in the embed glob is caught too.
func TestManifestIconsAreServed(t *testing.T) {
	env := newEnv(t)
	env.createAccount()

	for _, path := range []string{"/static/icon-192.png", "/static/icon-512.png"} {
		rec := env.do(http.MethodGet, path, nil, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("%s = %d, want 200; the manifest names a file the app does not serve", path, rec.Code)
			continue
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/png") {
			t.Errorf("%s Content-Type = %q, want image/png", path, ct)
		}
		// A PNG's magic bytes: a truncated or HTML-substituted file would still be
		// 200 with a length, so the signature is what says the browser can decode it.
		if body := rec.Body.Bytes(); len(body) < 8 || string(body[1:4]) != "PNG" {
			t.Errorf("%s is not a PNG", path)
		}
	}
}

// TestLayoutAdvertisesTheManifest keeps the link and the route from drifting: the
// manifest is only discovered through this tag, so a page without it is not
// installable no matter what /manifest.webmanifest returns. The page is an
// authenticated one, which is the case that matters — the dashboard is what the
// installed app opens.
func TestLayoutAdvertisesTheManifest(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	body := env.do(http.MethodGet, "/", nil, cookies).Body.String()
	for _, want := range []string{
		`rel="manifest" href="` + manifestURL + `"`,
		`rel="apple-touch-icon" href="/static/icon-192.png"`,
		`name="theme-color" content="` + chromeColor + `"`,
		`name="apple-mobile-web-app-capable" content="yes"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page is missing %q, so the app cannot be installed from it", want)
		}
	}
}

// TestNoServiceWorker is a deliberate absence, pinned so nobody adds one as a
// "completion" of the install work. A cache here reproduces the two failures
// AGENTS.md calls out: a stale invoice figure shown as current, and a POST retried
// from a cache as a duplicate payment. Installability does not need it.
func TestNoServiceWorker(t *testing.T) {
	env := newEnv(t)
	env.createAccount()
	cookies := env.login()

	body := env.do(http.MethodGet, "/", nil, cookies).Body.String()
	if strings.Contains(body, "serviceWorker") {
		t.Error("the page registers a service worker; nothing may cache an invoice figure")
	}
	// And nothing in the embedded assets is a worker to register. A 404 shape is
	// fine; a served script would mean one exists to be registered later.
	for _, name := range []string{"/static/sw.js", "/sw.js", "/service-worker.js"} {
		if rec := env.do(http.MethodGet, name, nil, cookies); rec.Code == http.StatusOK {
			t.Errorf("%s is served; a cache in this app is a wrong figure, not a faster page", name)
		}
	}
}
