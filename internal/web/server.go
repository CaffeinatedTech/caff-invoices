// Package web is the HTTP layer: routing, middleware and handlers.
package web

import (
	"io/fs"
	"log/slog"
	"net/http"
	"strings"

	"github.com/CaffeinatedTech/caff-invoices/internal/health"
	webassets "github.com/CaffeinatedTech/caff-invoices/web"
)

// Config is what the HTTP layer needs from the validated process
// configuration. It is a narrow struct rather than config.Config so this
// package cannot reach settings it has no business reading.
type Config struct {
	// BaseURL is the public origin, e.g. https://invoices.example.com. It
	// decides whether HSTS is sent.
	BaseURL string
	// Version is rendered in the page footer.
	Version string
}

// Server holds the dependencies the handlers need.
type Server struct {
	cfg     Config
	logger  *slog.Logger
	checker health.Checker
	render  *webassets.Renderer
	handler http.Handler
}

// New builds a Server and its routing table. Auth middleware is deliberately
// absent: it arrives in M2, and one that lets everything through would be
// worse than none.
func New(cfg Config, logger *slog.Logger, checker health.Checker) (*Server, error) {
	renderer, err := webassets.NewRenderer()
	if err != nil {
		return nil, err
	}
	staticFS, err := webassets.Static()
	if err != nil {
		return nil, err
	}

	s := &Server{
		cfg:     cfg,
		logger:  logger,
		checker: checker,
		render:  renderer,
	}
	s.handler = s.routes(staticFS)
	return s, nil
}

// Handler returns the fully wrapped handler, ready for http.Server.
func (s *Server) Handler() http.Handler {
	return middlewareChain(s.handler, s.cfg, s.logger)
}

// routes builds the mux. Which routes are public is decided here and nowhere
// else; at M0 that is /healthz, the placeholder page and the static assets.
func (s *Server) routes(staticFS fs.FS) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /{$}", s.handleHome)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(staticFS)))
	return mux
}

// homeData is the page model for home.html.
type homeData struct {
	Title   string
	Version string
}

// handleHome renders the one page this milestone has. It is a full-page
// render with no HTMX, so it works with JavaScript disabled (Q1).
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	// Render to a buffer first: a template error must not emit half a page
	// with a 200 already on the wire.
	var buf strings.Builder
	data := homeData{Title: "Scaffold", Version: s.cfg.Version}
	if err := s.render.Render(&buf, "home.html", data); err != nil {
		s.logger.ErrorContext(r.Context(), "render home", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(buf.String()))
}
