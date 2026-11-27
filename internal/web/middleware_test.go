package web

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestRequestLogHidesTheQueryString covers F12.2: a reset token in the query
// string must never appear in the log. The path is logged, the query is not.
func TestRequestLogHidesTheQueryString(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := requestLogger(ok, logger)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/invoices?reset_token=supersecret", nil))

	logged := logBuf.String()
	if !strings.Contains(logged, `"/invoices"`) {
		t.Errorf("log does not contain the path: %s", logged)
	}
	if strings.Contains(logged, "supersecret") {
		t.Errorf("log contains the query string: %s", logged)
	}
}

func TestRequestLogNeverLogsHeaders(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := requestLogger(ok, logger)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Cookie", "__Host-session=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if strings.Contains(logBuf.String(), "aaaa") {
		t.Errorf("log contains the session cookie: %s", logBuf.String())
	}
}

func TestRequestLogRecordsStatus(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	teapot := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	h := requestLogger(teapot, logger)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if !strings.Contains(logBuf.String(), `"status":418`) {
		t.Errorf("log does not record the status: %s", logBuf.String())
	}
}

// TestHealthPollIsQuiet checks the log level choice: a healthy health poll is
// debug (Docker polls it every 30s), an unhealthy one stays visible.
func TestHealthPollIsQuiet(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		wantLevel string
	}{
		{"healthy poll is quiet", http.StatusOK, "DEBUG"},
		{"unhealthy poll is a warning", http.StatusServiceUnavailable, "WARN"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
			})
			rec := httptest.NewRecorder()
			requestLogger(handler, logger).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

			if !strings.Contains(logBuf.String(), `"level":"`+tt.wantLevel+`"`) {
				t.Errorf("level for /healthz status %d = %s, want %s", tt.status, logBuf.String(), tt.wantLevel)
			}
		})
	}
}
