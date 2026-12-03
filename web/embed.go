// Package webassets embeds the HTML templates and static files served by
// internal/web.
//
// It is a separate package because //go:embed cannot reference a parent
// directory: the files must live under this package's own directory, which is
// the repository shape named in AGENTS.md (web/templates, web/static). Its
// package name differs from the directory so that importing it from
// internal/web does not read as importing itself.
package webassets

import (
	"embed"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"path"
	"strings"
)

//go:embed templates/layout.html templates/pages/*.html templates/partials/*.html
var templatesFS embed.FS

// The embed names extensions rather than the whole directory: embedding `static`
// also embeds static/README.md, which would then be publicly served at
// /static/README.md. A provenance note is developer documentation, not an asset.
//
//go:embed static/*.js static/*.css static/*.svg static/*.png
var staticFS embed.FS

// Renderer executes a page template inside the shared layout.
//
// Each page gets its own clone of the layout because every page defines the
// same "content" block; parsing them all into one namespace would leave the
// last file winning.
type Renderer struct {
	pages map[string]*template.Template
}

// NewRenderer parses the layout and every page template.
func NewRenderer() (*Renderer, error) {
	names, err := fs.Glob(templatesFS, "templates/pages/*.html")
	if err != nil {
		return nil, fmt.Errorf("glob page templates: %w", err)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no page templates found")
	}

	partials, err := fs.Glob(templatesFS, "templates/partials/*.html")
	if err != nil {
		return nil, fmt.Errorf("glob partial templates: %w", err)
	}

	funcs := template.FuncMap{
		// dict lets a shared partial be called with named arguments from a template:
		// {{template "empty" (dict "title" "…" "body" "…")}}. Without it every partial
		// needs a struct, which pushes view-model types into the web package for each
		// one. It errors on an odd argument count so a typo fails loudly at render
		// rather than producing a partial with a missing field.
		"dict": templateDict,
		// add1 is the 1-based row number a line error names ("line_1_quantity"),
		// from the 0-based index the editor keeps.
		"add1": func(i int) int { return i + 1 },
	}

	pages := make(map[string]*template.Template, len(names))
	for _, name := range names {
		// Every page gets the layout and every partial: a page can use any shared
		// component without declaring which it needs, and a partial that is missing
		// fails at parse time rather than at render time in front of a user.
		files := append([]string{"templates/layout.html"}, partials...)
		files = append(files, name)
		tmpl, err := template.New(path.Base(name)).Funcs(funcs).ParseFS(templatesFS, files...)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		pages[path.Base(name)] = tmpl
	}
	return &Renderer{pages: pages}, nil
}

// Render writes page (e.g. "home.html") into w. It renders to a buffer first
// so a template error mid-render cannot emit a half page with a 200 status.
func (r *Renderer) Render(w io.Writer, page string, data any) error {
	tmpl, ok := r.pages[page]
	if !ok {
		return fmt.Errorf("unknown page template %q", page)
	}
	var buf strings.Builder
	if err := tmpl.ExecuteTemplate(&buf, "layout", data); err != nil {
		return fmt.Errorf("render %s: %w", page, err)
	}
	_, err := io.WriteString(w, buf.String())
	return err
}

// Static returns the embedded static assets rooted at static/, so a request
// for /static/app.css maps to app.css.
func Static() (fs.FS, error) {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, fmt.Errorf("sub static: %w", err)
	}
	return sub, nil
}

// RenderPartial executes one named template (a "define" block) on its own, without
// the layout, for an HTMX response that swaps into an element rather than replacing
// the page. The name is a template name, not a file name.
func (r *Renderer) RenderPartial(w io.Writer, name string, data any) error {
	// Partials live in every page's set identically, so any page's set resolves the
	// name; using a named page keeps the lookup deterministic instead of relying on
	// map iteration order.
	for _, tmpl := range r.pages {
		if tmpl.Lookup(name) == nil {
			continue
		}
		var buf strings.Builder
		if err := tmpl.ExecuteTemplate(&buf, name, data); err != nil {
			return fmt.Errorf("render partial %s: %w", name, err)
		}
		_, err := io.WriteString(w, buf.String())
		return err
	}
	return fmt.Errorf("unknown partial template %q", name)
}

// templateDict builds a map from alternating string keys and values, for the
// data-passing form of {{template}}. html/template treats a map with string keys as
// a field-per-key value, so a partial can read .title etc.
func templateDict(kv ...any) (map[string]any, error) {
	if len(kv)%2 != 0 {
		return nil, fmt.Errorf("dict needs an even number of arguments, got %d", len(kv))
	}
	m := make(map[string]any, len(kv)/2)
	for i := 0; i < len(kv); i += 2 {
		key, ok := kv[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict key %d is not a string", i/2)
		}
		if _, dup := m[key]; dup {
			return nil, fmt.Errorf("dict has a duplicate key %q", key)
		}
		m[key] = kv[i+1]
	}
	return m, nil
}
