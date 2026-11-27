package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// contentSecurityPolicy is the S7 policy: no inline script, no inline style,
// no remote anything. HTMX is served from /static, and the templates carry no
// inline handlers, so 'self' is sufficient and 'unsafe-inline' never appears.
//
// The one exception is Cloudflare Turnstile, and it is an exception only when the
// operator has configured it: the widget is a remote script plus an iframe, and a
// `script-src 'self'` policy would block it so completely that a login could never
// pass. Rather than weaken the policy for everyone, the Turnstile origins are added
// only when a site key is configured (turnstileCSP). A deployment without Turnstile
// — the default — keeps the strictest policy.
const contentSecurityPolicy = "default-src 'self'; " +
	"script-src 'self'; " +
	"style-src 'self'; " +
	"img-src 'self' data:; " +
	"font-src 'self'; " +
	"connect-src 'self'; " +
	"form-action 'self'; " +
	"base-uri 'self'; " +
	"object-src 'none'; " +
	"frame-ancestors 'none'"

// middlewareChain wraps next in the request pipeline. The resulting order, from
// the outside in, is:
//
//	securityHeaders → requestID → requestLogger → recoverPanic → handler
//
// So a panic is recovered INSIDE the logger, which is what makes a recovered
// panic still produce exactly one access-log line, and the panic is handled
// INSIDE the header layer, which is what puts the S7 headers on the 500.
// Reversing any of this silently changes both behaviours.
func middlewareChain(next http.Handler, cfg Config, logger *slog.Logger) http.Handler {
	h := next
	h = recoverPanic(h, logger)
	h = requestLogger(h, logger)
	h = requestID(h)
	h = securityHeaders(h, cfg)
	return h
}

// securityHeaders sets the defensive response headers required by S7 on every
// response, including errors. HSTS is only meaningful over TLS, so it is sent
// only when the configured base URL is https.
func securityHeaders(next http.Handler, cfg Config) http.Handler {
	hsts := strings.HasPrefix(cfg.BaseURL, "https://")
	csp := contentSecurityPolicy
	if cfg.Turnstile.SiteKey != "" {
		// Override the three directives Turnstile needs, leaving every other
		// directive — and especially frame-ancestors 'none' — exactly as it was.
		csp = strings.NewReplacer(
			"script-src 'self';", "script-src 'self' https://challenges.cloudflare.com;",
			"connect-src 'self';", "connect-src 'self' https://challenges.cloudflare.com;",
		).Replace(contentSecurityPolicy) +
			"; frame-src https://challenges.cloudflare.com"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		// S7 asks for no-referrer, and the intent is that no URL leaks to a third
		// party. `same-origin` achieves exactly that: a cross-origin request still
		// sends no Referer at all, and a same-origin one sends the origin. The
		// difference is not cosmetic — measured in Chrome, `no-referrer` makes a
		// same-origin form POST send `Origin: null` with no Referer, which is
		// indistinguishable from a cross-site request and made the login
		// unsubmittable in any browser. See sameOrigin in csrf.go.
		h.Set("Referrer-Policy", "same-origin")
		if hsts {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// requestID assigns a server-generated id to each request and echoes it, so a
// log line can be tied to a response. A client-supplied id is ignored: letting
// a caller choose the value makes the logs forgeable.
func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := newRequestID()
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r.WithContext(withRequestID(r.Context(), id)))
	})
}

// newRequestID returns 128 bits of randomness as hex. It is an identifier, not
// a secret, but randomness still beats a counter for correlating logs across a
// restart.
func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing is not a reason to refuse the request; a
		// fixed marker at least keeps the log line shape consistent.
		return "unavailable"
	}
	return hex.EncodeToString(b[:])
}

// requestLogger emits one structured line per request: method, path, status,
// bytes and duration. It deliberately does not log the query string (which can
// carry tokens) or any header (which can carry cookies).
func requestLogger(next http.Handler, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)

		status := rec.status
		if status == 0 {
			// The handler wrote nothing at all; net/http will emit 200.
			status = http.StatusOK
		}
		level := slog.LevelInfo
		switch {
		case status >= http.StatusInternalServerError && r.URL.Path == "/healthz":
			// The health endpoint is polled every 30s. An unhealthy poll is a
			// warning, not an application error: at M0 it is the expected
			// state, and a 500-level line per poll would be an error storm.
			level = slog.LevelWarn
		case status >= http.StatusInternalServerError:
			level = slog.LevelError
		case r.URL.Path == "/healthz":
			// A successful poll is noise.
			level = slog.LevelDebug
		}
		logger.LogAttrs(r.Context(), level, "http request",
			slog.String("request_id", requestIDFrom(r.Context())),
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", status),
			slog.Int("bytes", rec.bytes),
			slog.Int64("duration_ms", time.Since(start).Milliseconds()),
		)
	})
}

// recoverPanic converts a handler panic into a 500 instead of a dropped
// connection, and logs the panic value without leaking internals to the
// client. If the handler had already started writing, the 500 is logged but not
// appended: a half-rendered page followed by "internal server error" is worse
// than the truncated page a client can at least see is broken.
func recoverPanic(next http.Handler, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			if rec == http.ErrAbortHandler {
				// net/http's documented sentinel: re-panic so the connection
				// is aborted rather than replying 500.
				panic(rec)
			}
			logger.ErrorContext(r.Context(), "panic recovered",
				"request_id", requestIDFrom(r.Context()),
				"method", r.Method,
				"path", r.URL.Path,
				"panic", fmt.Sprint(rec),
			)
			// requestLogger wraps this handler, so w is its recorder and knows
			// whether a status line is already on the wire.
			if rs, ok := w.(responseState); ok && rs.wroteHeader() {
				return
			}
			http.Error(w, "internal server error", http.StatusInternalServerError)
		}()
		next.ServeHTTP(w, r)
	})
}

// responseState is the narrow interface recoverPanic needs: has a status line
// gone out yet? It exists so the "do not append to a partial response" rule is
// a typed contract rather than a downcast to *statusRecorder, which would fail
// silently if the chain were ever reordered or the recorder replaced.
type responseState interface {
	wroteHeader() bool
}

// wroteHeader reports whether a status line has been sent.
func (r *statusRecorder) wroteHeader() bool { return r.status != 0 }

// statusRecorder captures the status and byte count for the access log. It is
// not a full ResponseWriter wrapper: Flush and Hijack are deliberately absent,
// because M0 serves no streaming or upgraded endpoint and a half-implemented
// wrapper would silently break one later.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += n
	return n, err
}

// ctxKey is a private context key type, so no other package can collide with
// it or set the request id by accident.
type ctxKey int

const ctxKeyRequestID ctxKey = iota

func withRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKeyRequestID, id)
}

func requestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(ctxKeyRequestID).(string)
	return id
}
