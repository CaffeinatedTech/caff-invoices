package web

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"
)

// checkTimeout bounds the health check so a wedged database cannot hang the
// endpoint Docker and Coolify poll.
const checkTimeout = 2 * time.Second

// healthResponse is the /healthz body. Status is explicit so a caller does not
// have to infer health from the HTTP code alone.
//
// It deliberately carries no error detail. /healthz is unauthenticated (it is on
// the allow-list), and at M1 the checker is a decrypting read whose failure text
// is the driver's: a filesystem path, "file is not a database", or a cipher
// diagnostic. Publishing that to anonymous callers would leak the shape of the
// data directory and, at worst, material derived from the key (F12.2/S3). The
// reason goes to the log, where an operator can see it and the internet cannot.
type healthResponse struct {
	Status string `json:"status"`
}

// handleHealthz reports whether this process can serve traffic (F12.3).
//
// The real check is a decrypting read of the database. At M0 no database
// exists, so this reports 503 unhealthy rather than claiming readiness. When M1
// lands, the store's checker is passed in and nothing here changes.
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), checkTimeout)
	defer cancel()

	body := healthResponse{Status: "ok"}
	status := http.StatusOK
	if err := s.checker.Check(ctx); err != nil {
		body = healthResponse{Status: "unhealthy"}
		status = http.StatusServiceUnavailable
		// The detail is for the operator, not for the caller. requestLogger has
		// already logged the status; this adds the reason.
		s.logger.WarnContext(r.Context(), "health check failed", slog.Any("err", err))
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// A health response that is served from a cache is a health check that
	// lies; Coolify and Docker both poll this on every interval.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		// The status line is already written; all that is left is the log.
		s.logger.ErrorContext(r.Context(), "encode health response", slog.Any("err", err))
	}
}
