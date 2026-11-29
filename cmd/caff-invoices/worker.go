package main

// The worker subcommand: the email queue and the bounce mailbox (F12.4, M7).
//
// It is a second long-lived process over the same encrypted database and volume, which
// F12.4 explicitly allows. It opens the store the same way serve does (one code path to the
// key), builds the same sender and poller, and loops until SIGINT/SIGTERM drains cleanly
// (F12.7).
//
// `--once` exists for two reasons, both of them honesty: it lets the acceptance drill run a
// real drain from a terminal and read the result, and it means a misconfigured deployment can
// be diagnosed without starting a loop that a supervisor will keep restarting.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/CaffeinatedTech/caff-invoices/internal/config"
	"github.com/CaffeinatedTech/caff-invoices/internal/invoice"
	"github.com/CaffeinatedTech/caff-invoices/internal/invoicedoc"
	"github.com/CaffeinatedTech/caff-invoices/internal/mail"
	"github.com/CaffeinatedTech/caff-invoices/internal/pdf"
	"github.com/CaffeinatedTech/caff-invoices/internal/store"
	"github.com/CaffeinatedTech/caff-invoices/internal/worker"
)

// cmdWorker runs the scheduler loop.
func cmdWorker(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("worker", stderr)
	once := fs.Bool("once", false, "drain the queue and poll bounces once, then exit (for a drill)")
	interval := fs.Duration("interval", 0, "override the email-queue interval, e.g. 5s")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := newLogger(stdout, cfg)

	key, err := cfg.KeyBytes()
	if err != nil {
		return err
	}
	// Open, not Create: the worker must never invent a database. If the serve process has
	// not migrated yet, that is a startup order problem, not something to paper over.
	st, err := store.Open(cfg.DataDir, key)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()
	logger.Info("worker: database open", "version", version)

	sender, err := buildSender(cfg, st, logger)
	if err != nil {
		return err
	}
	poller, err := buildPoller(cfg, st, logger)
	if err != nil {
		return err
	}

	// The preflight is loud and explicit rather than a per-send surprise (F10's
	// "startup preflight refuses to send when SMTP config is incomplete").
	if !sender.SMTPConfigured() {
		logger.Warn("worker: SMTP is not configured, so no email will be sent",
			"missing", sender.MissingConfig())
	}
	if !poller.Configured() {
		logger.Warn("worker: bounce polling is not configured, so delivery failures will not be recorded",
			"missing", poller.Missing())
	}

	// The recurring scheduler (M12). Both halves are needed for generation to happen: the
	// allocator numbers the invoice and the delivery decision queues or holds its email. If
	// either is absent nothing is generated, which is the correct failure — an invoice
	// issued with no delivery decision is exactly what F11.7 forbids.
	alloc, err := invoice.NewAllocator(store.NewSequencer(st.DB()), cfg.InvoiceTemplate)
	if err != nil {
		return err
	}
	recurringSender := mail.NewRecurringSender(smtpConfigFrom(cfg))

	// The document renderer, in the generation transaction (M12's P0). The pdf bytes are
	// produced here because internal/store must not import internal/pdf, and stored through
	// the same seam so an invoice and its PDF commit together.
	// It receives the invoice generation just wrote (not an id): reading it back would need a
	// query, and a pool read inside the write lock cannot see the uncommitted row — that was
	// the first version of this fix, and the drill showed it failing with "store: not found".
	renderDoc := func(ctx context.Context, ex store.Execer, inv store.Invoice) error {
		data, filename, err := invoicedoc.Render(inv, workerIdentity(cfg), cfg.GSTRegistered)
		if err != nil {
			return err
		}
		_, _, err = store.StoreDocumentIn(ctx, ex, store.DocumentInput{
			InvoiceID:        inv.ID,
			GeneratorVersion: pdf.GeneratorVersion,
			Filename:         filename,
			Bytes:            data,
		})
		return err
	}

	deps := worker.Deps{Store: st, Sender: sender, Poller: poller, Logger: logger,
		Intervals: worker.DefaultIntervals(),
		Allocator: alloc, Recurring: recurringSender, RenderDocument: renderDoc,
		GSTRegistered: cfg.GSTRegistered}
	if *interval > 0 {
		deps.Intervals.EmailQueue = *interval
	}

	if *once {
		summary, err := worker.RunOnce(ctx, deps)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "queue rows before this pass: %d\n", summary.QueueRows)
		fmt.Fprintf(stdout, "sent=%d retried=%d failed=%d recovered=%d\n",
			summary.Result.Sent, summary.Result.Retried, summary.Result.Failed, summary.Result.Recovered)
		if poller.Configured() {
			fmt.Fprintf(stdout, "bounces: fetched=%d hard=%d soft=%d ignored=%d\n",
				summary.Bounce.Fetched, summary.Bounce.Hard, summary.Bounce.Soft, summary.Bounce.Ignored)
		}
		return nil
	}

	// A fresh signal context: `run` already installs one, but the worker is the process
	// that must drain, and relying on the outer one makes the drain's lifetime depend on a
	// caller that has no reason to care.
	loopCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	err = worker.Run(loopCtx, deps)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// smtpConfigFrom is the one place the SMTP block is built, so the queue, the recurring
// scheduler and the manual send cannot disagree about the From address or the envelope
// sender.
func smtpConfigFrom(cfg config.Config) mail.SMTPConfig {
	return mail.SMTPConfig{
		Host:         cfg.SMTP.Host,
		Port:         cfg.SMTP.Port,
		User:         cfg.SMTP.User,
		Pass:         cfg.SMTP.Pass.Reveal(),
		From:         cfg.SMTP.From,
		EnvelopeFrom: cfg.SMTP.EnvelopeFrom,
		ReplyTo:      cfg.ReplyToMailbox(),
		Timeout:      30 * time.Second,
		HELO:         heloName(cfg.BaseURL),
	}
}

// workerIdentity maps the configuration to the seller details the renderer prints. It mirrors
// the web layer's invoiceIdentity, which is the price of the two entry points having separate
// config structs; the alternative (web importing worker or vice versa) is worse.
func workerIdentity(cfg config.Config) invoicedoc.Identity {
	return invoicedoc.Identity{
		Name:        cfg.Business.Name,
		ABN:         cfg.Business.ABN,
		Address:     cfg.Business.Address,
		Email:       cfg.Business.Email,
		Phone:       cfg.Business.Phone,
		BSB:         cfg.Bank.BSB,
		AccountNo:   cfg.Bank.AccountNo,
		AccountName: cfg.Bank.AccountName,
		PayID:       cfg.Bank.PayID,
	}
}

// buildSender is shared by the worker and the serve path, so the two cannot disagree about
// which transport or identity an invoice email uses.
func buildSender(cfg config.Config, st *store.Store, logger *slog.Logger) (*mail.Sender, error) {
	smtpCfg := smtpConfigFrom(cfg)
	transport := mail.NewSMTPTransport(smtpCfg, logger)
	return mail.NewSender(mail.SenderConfig{
		Store:     st,
		Transport: transport,
		SMTP:      smtpCfg,
		Identity: mail.Identity{
			Seller: mail.Seller{
				Name:  cfg.Business.Name,
				ABN:   cfg.Business.ABN,
				Email: cfg.Business.Email,
				Phone: cfg.Business.Phone,
			},
			Payment: mail.PaymentDetails{
				BSB:         cfg.Bank.BSB,
				AccountNo:   cfg.Bank.AccountNo,
				AccountName: cfg.Bank.AccountName,
				PayID:       cfg.Bank.PayID,
			},
		},
		GSTRegistered: cfg.GSTRegistered,
		Logger:        logger,
	})
}

// buildPoller is the bounce mailbox.
func buildPoller(cfg config.Config, st *store.Store, logger *slog.Logger) (*mail.BouncePoller, error) {
	imapPort := cfg.Bounce.Port
	if imapPort == 0 {
		// Pick the port by TLS mode when the operator did not name one: 993 is implicit
		// TLS, 143 is STARTTLS. Defaulting to 143 rather than 993 keeps the common
		// self-hosted Stalwart setup (STARTTLS on 143) working out of the box.
		imapPort = 143
	}
	return mail.NewBouncePoller(mail.PollerConfig{
		Store: st,
		IMAP: mail.BounceIMAPConfig{
			Host:    cfg.Bounce.Host,
			Port:    imapPort,
			User:    cfg.Bounce.User,
			Pass:    cfg.Bounce.Pass.Reveal(),
			Mailbox: cfg.Bounce.Mailbox,
			TLS:     imapPort == 993,
			Timeout: 60 * time.Second,
		},
		Logger: logger,
	})
}

// heloName derives the EHLO name from the base URL's host. A HELO that does not match the
// sending host's PTR record is a deliverability problem, and the base URL's host is the
// best guess this app has; the runbook says to set it explicitly if it differs.
func heloName(baseURL string) string {
	// config.BaseURL has been validated to be an origin, so trimming the scheme is enough.
	for _, prefix := range []string{"https://", "http://"} {
		if len(baseURL) > len(prefix) && baseURL[:len(prefix)] == prefix {
			return baseURL[len(prefix):]
		}
	}
	return ""
}
