package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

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

	srv, err := web.New(web.Config{BaseURL: cfg.BaseURL, Version: version}, logger, st)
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
	logger := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if cfg.Disable2FA {
		// Break-glass setting: loud, and on every start, because a silently
		// disabled second factor is how a temporary measure becomes permanent.
		logger.Warn("CAFF_DISABLE_2FA is set: two-factor authentication is off")
	}
	return logger
}
