package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/auth"
	"github.com/CaffeinatedTech/caff-invoices/internal/config"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
	"github.com/CaffeinatedTech/caff-invoices/internal/web"
)

// Timeouts on the server. ReadHeaderTimeout is the one that matters: without
// it a slow-header client can hold a connection open indefinitely, which is
// the cheapest denial of service there is.
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 15 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 60 * time.Second
	shutdownGrace     = 15 * time.Second

	// quarantineGrace is how long a refused import's file is kept before the startup
	// sweep removes it (ADR-011). A week is enough to investigate a failure and retry
	// the parse, and short enough that a forgotten file does not become permanent.
	quarantineGrace = 7 * 24 * time.Hour
)

// cmdServe runs the HTTP server until it receives SIGINT/SIGTERM, then shuts
// down gracefully (F12.7).
func cmdServe(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("serve", stderr)
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := newLogger(stdout, cfg)

	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}

	// A bad key or a missing file is a startup error, not a 503 loop: a process
	// that cannot decrypt its database cannot serve traffic at all (S2, F12.3).
	key, err := cfg.KeyBytes()
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.DataDir, key)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()

	// Sweep the kept statement files a refused import left behind (F7.9, ADR-011).
	// It runs before serving so a crash loop cannot accumulate personal financial
	// documents on the volume; a sweep failure is logged and does not stop the
	// process, because the app is still usable without it.
	//
	// The sweep lives in internal/web because it owns the files: a quarantined
	// statement is named by a generated opaque key, not by the uploaded filename the
	// statement row records (docs/reviews/M9-statements.md F3).
	if dir, derr := statementsDir(cfg.DataDir); derr != nil {
		logger.Warn("locate the statement quarantine directory", "err", derr)
	} else if removed, serr := web.SweepQuarantine(dir, quarantineGrace, time.Now()); serr != nil {
		logger.Warn("sweep quarantined statement files", "err", serr)
	} else if len(removed) > 0 {
		logger.Info("removed stale quarantined statement files", "count", len(removed))
	}

	// Authentication is constructed before the HTTP layer, and the HTTP layer
	// refuses to build without it (web.New). A server that could start with the gate
	// absent is a server that will one day be started with it absent.
	authSvc, err := auth.NewService(st.DB(), auth.Config{
		Params: auth.Params{
			MemoryKiB:   cfg.Argon2.MemoryKiB,
			Time:        cfg.Argon2.Time,
			Parallelism: cfg.Argon2.Parallelism,
		},
		TTLs: auth.SessionTTLs{
			// The sliding window is the configured session lifetime; the absolute cap
			// is twice it (F1.5). Two-to-one means an active user is never logged out
			// and a stolen cookie dies within a bounded period.
			Idle:     cfg.SessionTTL,
			Absolute: 2 * cfg.SessionTTL,
		},
		Disable2FA:   cfg.Disable2FA,
		BusinessName: cfg.Business.Name,
		Logger:       logger,
	})
	if err != nil {
		return fmt.Errorf("initialise authentication: %w", err)
	}

	// Startup sweeps (ADR-005, F1.8): expired sessions and old attempt rows are
	// housekeeping, and doing it here means the table does not grow for ever on a
	// tool nobody prunes. A failure is logged, not fatal: neither sweep affects the
	// correctness of a request.
	sweepAtStartup(ctx, st, logger)

	// The mail sender is built here so the invoice screen can queue a send and show the
	// SMTP preflight. It is NOT drained in this process: the worker does that (F10.7,
	// F12.4), because a send must not be on an HTTP request's path. A sender built with
	// an unconfigured SMTP block still refuses correctly and reports what is missing, which
	// is what puts the warning on Settings instead of a dead button on an invoice.
	sender, err := buildSender(cfg, st, logger)
	if err != nil {
		return err
	}
	if !sender.SMTPConfigured() {
		logger.Warn("SMTP is not configured: invoices cannot be emailed until CAFF_SMTP_* is set",
			"missing", sender.MissingConfig())
	}

	var turnstile web.TurnstileVerifier
	if cfg.Turnstile.SiteKey != "" {
		// Reveal, not a cast: config.Secret exists so a credential cannot leak by
		// accident, and `grep Reveal` is then the complete list of places one leaves
		// the configuration object. This is one of them.
		turnstile = web.NewTurnstile(cfg.Turnstile.Secret.Reveal())
	}

	srv, err := web.New(web.Deps{
		Config: web.Config{
			BaseURL:         cfg.BaseURL,
			Version:         version,
			TrustProxy:      cfg.TrustProxy,
			BusinessName:    cfg.Business.Name,
			SessionAbsolute: 2 * cfg.SessionTTL,
			Turnstile: struct {
				SiteKey string
				Secret  string
			}{SiteKey: cfg.Turnstile.SiteKey},
			DataDir:         cfg.DataDir,
			GSTRegistered:   cfg.GSTRegistered,
			InvoiceTemplate: cfg.InvoiceTemplate,
			Business: web.BusinessIdentity{
				Name:        cfg.Business.Name,
				ABN:         cfg.Business.ABN,
				Address:     cfg.Business.Address,
				Email:       cfg.Business.Email,
				Phone:       cfg.Business.Phone,
				BSB:         cfg.Bank.BSB,
				AccountNo:   cfg.Bank.AccountNo,
				AccountName: cfg.Bank.AccountName,
				PayID:       cfg.Bank.PayID,
			},
		},
		Logger:          logger,
		Checker:         st,
		Auth:            authSvc,
		Store:           st,
		SessionIdle:     cfg.SessionTTL,
		SessionAbsolute: 2 * cfg.SessionTTL,
		Turnstile:       turnstile,
		Sequencer:       store.NewSequencer(st.DB()),
		Sender:          sender,
	})
	if err != nil {
		return err
	}

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("listening", "addr", cfg.ListenAddr, "version", version)
		errCh <- httpSrv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		logger.Info("shutdown requested, draining")
	}

	// A fresh context: ctx is already cancelled by the signal, so reusing it
	// would abort every in-flight request instead of draining them.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	logger.Info("stopped cleanly")
	return nil
}

// newLogger returns the structured logger (F12.2). JSON is the container
// format; a person reading a terminal gets the same fields, one per line.
func newLogger(stdout io.Writer, cfg config.Config) *slog.Logger {
	// Debug is opt-in (S3) and exists for the redaction drill and for diagnosing a live
	// problem; the redaction test is what proves it is safe to turn on.
	level := slog.LevelInfo
	if cfg.LogLevel == "debug" {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: level}))
	if cfg.Disable2FA {
		// Break-glass setting: loud, and on every start, because a silently
		// disabled second factor is how a temporary measure becomes permanent.
		logger.Warn("CAFF_DISABLE_2FA is set: two-factor authentication is off")
	}
	return logger
}

// sweepAtStartup removes rows that can never be useful again. It is deliberately
// best-effort: a locked database at boot should not stop the server, and a sweep
// that fails is retried on the next start.
func sweepAtStartup(ctx context.Context, st *store.Store, logger *slog.Logger) {
	sweepCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if n, err := store.SweepExpiredSessions(sweepCtx, st.DB()); err != nil {
		logger.Warn("could not sweep expired sessions", "err", err)
	} else if n > 0 {
		logger.Info("swept expired sessions", "rows", n)
	}
	if n, err := store.SweepOldLoginAttempts(sweepCtx, st.DB(), time.Now().Add(-auth.AttemptWindow)); err != nil {
		logger.Warn("could not sweep old login attempts", "err", err)
	} else if n > 0 {
		logger.Info("swept old login attempts", "rows", n)
	}
}

// statementsDir is where refused-import files are kept: inside the data directory, so
// backups and the volume layout stay one tree. It mirrors web's directory rule, which
// is why the two must agree — a sweep pointed at the wrong directory silently leaves
// personal financial documents on the volume.
func statementsDir(dataDir string) (string, error) {
	if dataDir == "" {
		return "", errors.New("no data directory configured")
	}
	return filepath.Join(dataDir, "statements"), nil
}
