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
// have to infer health from the HTTP code alone, and Error carries the reason
// when unhealthy — which at M0 is always "no database configured".
type healthResponse struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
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
		body = healthResponse{Status: "unhealthy", Error: err.Error()}
		status = http.StatusServiceUnavailable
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
