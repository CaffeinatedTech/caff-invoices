package web

// The web app manifest, so the app can be installed to a phone's home screen.
//
// It is not a PWA in the offline sense and deliberately not: there is no service
// worker. A cached invoice list is a stale figure, and a replayed POST is a
// duplicate payment — the two failures this app must not have. Installability and
// offline caching are separate features in every browser, so this serves the first
// and refuses the second (F12.10).

import (
	"encoding/json"
	"net/http"
)

// manifest is the subset of the Web Application Manifest an installable app needs.
// Every field is a constant or an encoded string; nothing is interpolated into
// markup, so there is no escaping question to get wrong.
type manifest struct {
	Name        string         `json:"name"`
	ShortName   string         `json:"short_name"`
	Description string         `json:"description"`
	StartURL    string         `json:"start_url"`
	Scope       string         `json:"scope"`
	Display     string         `json:"display"`
	ThemeColor  string         `json:"theme_color"`
	Background  string         `json:"background_color"`
	Icons       []manifestIcon `json:"icons"`
}

type manifestIcon struct {
	Src   string `json:"src"`
	Type  string `json:"type"`
	Sizes string `json:"sizes"`
}

// manifestURL is the link the layout renders into <head>, kept here so the template
// and the route cannot drift to different strings.
const manifestURL = "/manifest.webmanifest"

// chromeColor is the light palette's page chrome, used for both the manifest's
// theme and the page's `theme-color` meta. It matches the icon's tile (#0f172a) and
// the light palette; it is not the account's dark palette, because a manifest
// cannot be themed per account and the install surface is a launcher, not a page.
// Both spellings of the same constant are pinned by a test: layout.html has no model
// field for it, so the template carries the literal and this file carries the
// manifest's copy, and a test asserts they agree.
const chromeColor = "#0f172a"

// manifestShortName is what a launcher labels the icon with, fixed rather than the
// business name: an Android home screen truncates at roughly twelve characters, so a
// configured name arrives as "Acme Welding Pty Lt…". The full name is in `name`.
const manifestShortName = "Invoices"

// handleManifest serves the manifest.
//
// Two decisions here are forced by browser behaviour rather than taste:
//
//   - The manifest must be same-origin with the scope it claims, so it is served
//     from the app's own root rather than /static: a manifest's relative URLs
//     resolve against its own URL, and scope "/" from /static/… is not the origin.
//   - start_url is "/", not ".", so the installed app starts at the dashboard
//     rather than at the manifest's parent directory.
//
// The state is a constant, so it is cacheable; Cache-Control says so. It is on the
// public allow-list because a browser fetches it while deciding whether the page is
// installable, which can happen before a session exists — and it contains nothing
// but the business name, which is printed on every invoice anyway.
func (s *Server) handleManifest(w http.ResponseWriter, r *http.Request) {
	name := s.cfg.BusinessName
	if name == "" {
		name = "caff-invoices"
	}
	body, err := json.Marshal(manifest{
		Name:        name,
		ShortName:   manifestShortName,
		Description: "Invoices, payments and expenses.",
		StartURL:    "/",
		Scope:       "/",
		Display:     "standalone",
		ThemeColor:  chromeColor,
		Background:  chromeColor,
		Icons: []manifestIcon{
			{Src: "/static/icon-192.png", Type: "image/png", Sizes: "192x192"},
			{Src: "/static/icon-512.png", Type: "image/png", Sizes: "512x512"},
		},
	})
	if err != nil {
		// Every field above is a string or a slice of strings: a marshal failure is
		// a bug, not input, so it is logged rather than explained to the caller.
		s.logger.ErrorContext(r.Context(), "marshal manifest", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(body)
}
