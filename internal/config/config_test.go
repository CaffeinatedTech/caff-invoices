package config

import (
	"strings"
	"testing"
	"time"
)

// validEnv is a minimal complete environment: every required variable with a
// plausible value and nothing optional. Individual tests start here and break
// one thing.
func validEnv() map[string]string {
	return map[string]string{
		"CAFF_DATA_DIR":         "/data",
		"CAFF_DB_KEY":           strings.Repeat("ab", 32), // 32 bytes as hex
		"CAFF_BASE_URL":         "https://invoices.example.com",
		"CAFF_BUSINESS_NAME":    "Acme Welding",
		"CAFF_BUSINESS_ABN":     "12 345 678 901",
		"CAFF_BUSINESS_ADDRESS": "1 Example St, Exampletown NSW 2000",
		"CAFF_BUSINESS_EMAIL":   "invoices@example.com",
		"CAFF_BUSINESS_PHONE":   "0400 000 000",
		"CAFF_BSB":              "000-000",
		"CAFF_ACCOUNT_NO":       "000000",
		"CAFF_ACCOUNT_NAME":     "Acme Welding",
	}
}

func lookupFrom(env map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
}

func TestLoadFromMinimalEnvironment(t *testing.T) {
	cfg, err := LoadFrom(lookupFrom(validEnv()))
	if err != nil {
		t.Fatalf("LoadFrom() error = %v", err)
	}

	if cfg.DataDir != "/data" {
		t.Errorf("DataDir = %q, want /data", cfg.DataDir)
	}
	if cfg.ListenAddr != ":8080" {
		t.Errorf("ListenAddr = %q, want the default :8080", cfg.ListenAddr)
	}
	if cfg.SessionTTL != 720*time.Hour {
		t.Errorf("SessionTTL = %v, want 720h", cfg.SessionTTL)
	}
	if cfg.TrustProxy {
		t.Error("TrustProxy = true, want false by default")
	}
	if cfg.GSTRegistered {
		t.Error("GSTRegistered = true, want false by default (F5a)")
	}
	if cfg.Disable2FA {
		t.Error("Disable2FA = true, want false by default")
	}
	if cfg.InvoiceTemplate != "INV-{year}-{seq}" {
		t.Errorf("InvoiceTemplate = %q, want the default", cfg.InvoiceTemplate)
	}
	if cfg.InvoiceStart != 1 {
		t.Errorf("InvoiceStart = %d, want 1", cfg.InvoiceStart)
	}
	if cfg.SMTP.Host != "" || cfg.Bounce.Host != "" || cfg.Turnstile.SiteKey != "" {
		t.Error("optional integrations should be off when unset")
	}
	if cfg.Business.ABN != "12345678901" {
		t.Errorf("Business.ABN = %q, want the digits only", cfg.Business.ABN)
	}
	if cfg.Bank.BSB != "000-000" {
		t.Errorf("Bank.BSB = %q, want normalized 000-000", cfg.Bank.BSB)
	}
}

// TestLoadFromMissingRequired covers every variable the app cannot start
// without. Each case asserts the error names the variable, because F12.1
// requires the operator to be told which one is wrong.
func TestLoadFromMissingRequired(t *testing.T) {
	required := []string{
		"CAFF_DATA_DIR",
		"CAFF_DB_KEY",
		"CAFF_BASE_URL",
		"CAFF_BUSINESS_NAME",
		"CAFF_BUSINESS_ABN",
		"CAFF_BUSINESS_ADDRESS",
		"CAFF_BUSINESS_EMAIL",
		"CAFF_BUSINESS_PHONE",
		"CAFF_BSB",
		"CAFF_ACCOUNT_NO",
		"CAFF_ACCOUNT_NAME",
	}

	for _, name := range required {
		t.Run(name, func(t *testing.T) {
			env := validEnv()
			delete(env, name)

			_, err := LoadFrom(lookupFrom(env))
			if err == nil {
				t.Fatalf("%s missing: LoadFrom() succeeded, want an error naming it", name)
			}
			if !strings.Contains(err.Error(), name) {
				t.Fatalf("error %q does not name %s", err, name)
			}
		})
	}
}

func TestLoadFromBlankRequiredIsMissing(t *testing.T) {
	env := validEnv()
	env["CAFF_DATA_DIR"] = "   "

	_, err := LoadFrom(lookupFrom(env))
	if err == nil || !strings.Contains(err.Error(), "CAFF_DATA_DIR") {
		t.Fatalf("blank CAFF_DATA_DIR: err = %v, want an error naming it", err)
	}
}

func TestLoadFromReportsEveryProblemAtOnce(t *testing.T) {
	env := validEnv()
	delete(env, "CAFF_DATA_DIR")
	delete(env, "CAFF_BSB")

	_, err := LoadFrom(lookupFrom(env))
	if err == nil {
		t.Fatal("want an error")
	}
	for _, name := range []string{"CAFF_DATA_DIR", "CAFF_BSB"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not name %s", err, name)
		}
	}
}

func TestLoadFromInvalidValues(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value string
	}{
		{"db key too short", "CAFF_DB_KEY", "abcd"},
		{"db key not hex", "CAFF_DB_KEY", strings.Repeat("zz", 32)},
		{"base url not absolute", "CAFF_BASE_URL", "invoices.example.com"},
		{"base url wrong scheme", "CAFF_BASE_URL", "ftp://example.com"},
		{"listen addr no port", "CAFF_LISTEN_ADDR", "localhost"},
		{"listen addr not a port", "CAFF_LISTEN_ADDR", ":http"},
		{"trust proxy not bool", "CAFF_TRUST_PROXY", "yes"},
		{"session ttl not duration", "CAFF_SESSION_TTL", "30 days"},
		{"session ttl zero", "CAFF_SESSION_TTL", "0s"},
		{"gst registered not bool", "CAFF_GST_REGISTERED", "on"},
		{"disable 2fa not bool", "CAFF_DISABLE_2FA", "on"},
		{"abn wrong length", "CAFF_BUSINESS_ABN", "12345"},
		{"abn not digits", "CAFF_BUSINESS_ABN", "12 345 678 90X"},
		{"business email invalid", "CAFF_BUSINESS_EMAIL", "not-an-email"},
		{"bsb not six digits", "CAFF_BSB", "1234"},
		{"account no too short", "CAFF_ACCOUNT_NO", "1234"},
		{"account no too long", "CAFF_ACCOUNT_NO", "12345678901"},
		{"invoice template without seq", "CAFF_INVOICE_TEMPLATE", "INV-{year}"},
		{"invoice template unknown placeholder", "CAFF_INVOICE_TEMPLATE", "INV-{year}-{n}"},
		{"invoice start not a number", "CAFF_INVOICE_START", "one"},
		{"invoice start negative", "CAFF_INVOICE_START", "-5"},
		{"invoice start zero", "CAFF_INVOICE_START", "0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := validEnv()
			env[tt.key] = tt.value

			_, err := LoadFrom(lookupFrom(env))
			if err == nil {
				t.Fatalf("%s=%q: LoadFrom() succeeded, want an error naming %s", tt.key, tt.value, tt.key)
			}
			if !strings.Contains(err.Error(), tt.key) {
				t.Fatalf("error %q does not name %s", err, tt.key)
			}
		})
	}
}

func TestLoadFromOptionals(t *testing.T) {
	tests := []struct {
		name  string
		env   map[string]string
		check func(t *testing.T, cfg Config)
	}{
		{
			name: "listen addr override",
			env:  map[string]string{"CAFF_LISTEN_ADDR": "127.0.0.1:9000"},
			check: func(t *testing.T, cfg Config) {
				if cfg.ListenAddr != "127.0.0.1:9000" {
					t.Errorf("ListenAddr = %q", cfg.ListenAddr)
				}
			},
		},
		{
			name: "trust proxy",
			env:  map[string]string{"CAFF_TRUST_PROXY": "true"},
			check: func(t *testing.T, cfg Config) {
				if !cfg.TrustProxy {
					t.Error("TrustProxy = false, want true")
				}
			},
		},
		{
			name: "session ttl",
			env:  map[string]string{"CAFF_SESSION_TTL": "24h"},
			check: func(t *testing.T, cfg Config) {
				if cfg.SessionTTL != 24*time.Hour {
					t.Errorf("SessionTTL = %v", cfg.SessionTTL)
				}
			},
		},
		{
			name: "base url trailing slash removed",
			env:  map[string]string{"CAFF_BASE_URL": "https://invoices.example.com/"},
			check: func(t *testing.T, cfg Config) {
				if cfg.BaseURL != "https://invoices.example.com" {
					t.Errorf("BaseURL = %q", cfg.BaseURL)
				}
			},
		},
		{
			name: "bsb without dash normalized",
			env:  map[string]string{"CAFF_BSB": "000000"},
			check: func(t *testing.T, cfg Config) {
				if cfg.Bank.BSB != "000-000" {
					t.Errorf("Bank.BSB = %q", cfg.Bank.BSB)
				}
			},
		},
		{
			name: "payid",
			env:  map[string]string{"CAFF_PAYID": "pay@example.com"},
			check: func(t *testing.T, cfg Config) {
				if cfg.Bank.PayID != "pay@example.com" {
					t.Errorf("Bank.PayID = %q", cfg.Bank.PayID)
				}
			},
		},
		{
			name: "invoice template with year",
			env:  map[string]string{"CAFF_INVOICE_TEMPLATE": "ACME/{year}/{seq}"},
			check: func(t *testing.T, cfg Config) {
				if cfg.InvoiceTemplate != "ACME/{year}/{seq}" {
					t.Errorf("InvoiceTemplate = %q", cfg.InvoiceTemplate)
				}
			},
		},
		{
			name: "invoice start",
			env:  map[string]string{"CAFF_INVOICE_START": "4200"},
			check: func(t *testing.T, cfg Config) {
				if cfg.InvoiceStart != 4200 {
					t.Errorf("InvoiceStart = %d", cfg.InvoiceStart)
				}
			},
		},
		{
			name: "gst registered",
			env:  map[string]string{"CAFF_GST_REGISTERED": "true"},
			check: func(t *testing.T, cfg Config) {
				if !cfg.GSTRegistered {
					t.Error("GSTRegistered = false, want true")
				}
			},
		},
		{
			name: "disable 2fa",
			env:  map[string]string{"CAFF_DISABLE_2FA": "true"},
			check: func(t *testing.T, cfg Config) {
				if !cfg.Disable2FA {
					t.Error("Disable2FA = false, want true")
				}
			},
		},
		{
			name: "smtp complete",
			env: map[string]string{
				"CAFF_SMTP_HOST":          "smtp.example.com",
				"CAFF_SMTP_PORT":          "587",
				"CAFF_SMTP_USER":          "invoices@example.com",
				"CAFF_SMTP_PASS":          "placeholder-smtp-password", // synthetic test value
				"CAFF_SMTP_FROM":          "Acme Welding <invoices@example.com>",
				"CAFF_SMTP_ENVELOPE_FROM": "bounces@example.com",
			},
			check: func(t *testing.T, cfg Config) {
				if cfg.SMTP.Host != "smtp.example.com" || cfg.SMTP.Port != 587 {
					t.Errorf("SMTP = %+v", cfg.SMTP.Host)
				}
				if cfg.SMTP.From != "Acme Welding <invoices@example.com>" {
					t.Errorf("SMTP.From = %q, want the full mailbox with display name (F10.4)", cfg.SMTP.From)
				}
				if cfg.SMTP.EnvelopeFrom != "bounces@example.com" {
					t.Errorf("SMTP.EnvelopeFrom = %q", cfg.SMTP.EnvelopeFrom)
				}
			},
		},
		{
			name: "bounce imap complete with default mailbox",
			env: map[string]string{
				"CAFF_BOUNCE_IMAP_HOST": "imap.example.com",
				"CAFF_BOUNCE_IMAP_PORT": "993",
				"CAFF_BOUNCE_IMAP_USER": "bounces@example.com",
				"CAFF_BOUNCE_IMAP_PASS": "placeholder-imap-password", // synthetic test value
			},
			check: func(t *testing.T, cfg Config) {
				if cfg.Bounce.Mailbox != "INBOX" {
					t.Errorf("Bounce.Mailbox = %q, want the INBOX default", cfg.Bounce.Mailbox)
				}
			},
		},
		{
			name: "turnstile complete",
			env: map[string]string{
				"CAFF_TURNSTILE_SITE_KEY": "1x00000000000000000000AA",
				"CAFF_TURNSTILE_SECRET":   "1x0000000000000000000000000000000AA",
			},
			check: func(t *testing.T, cfg Config) {
				if cfg.Turnstile.SiteKey != "1x00000000000000000000AA" {
					t.Errorf("Turnstile.SiteKey = %q", cfg.Turnstile.SiteKey)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := validEnv()
			for k, v := range tt.env {
				env[k] = v
			}
			cfg, err := LoadFrom(lookupFrom(env))
			if err != nil {
				t.Fatalf("LoadFrom() error = %v", err)
			}
			tt.check(t, cfg)
		})
	}
}

// TestLoadFromPartialIntegration checks the all-or-nothing rule for the three
// optional integrations: half-configured mail is a startup error, because the
// alternative is discovering it when an invoice fails to send.
func TestLoadFromPartialIntegration(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{
			name:    "smtp host without port",
			env:     map[string]string{"CAFF_SMTP_HOST": "smtp.example.com"},
			wantErr: "CAFF_SMTP_PORT",
		},
		{
			name: "smtp without from",
			env: map[string]string{
				"CAFF_SMTP_HOST": "smtp.example.com",
				"CAFF_SMTP_PORT": "587",
				"CAFF_SMTP_USER": "invoices@example.com",
				"CAFF_SMTP_PASS": "placeholder-smtp-password", // synthetic test value
			},
			wantErr: "CAFF_SMTP_FROM",
		},
		{
			name:    "smtp invalid port",
			env:     map[string]string{"CAFF_SMTP_HOST": "smtp.example.com", "CAFF_SMTP_PORT": "70000"},
			wantErr: "CAFF_SMTP_PORT",
		},
		{
			name:    "smtp invalid from",
			env:     map[string]string{"CAFF_SMTP_HOST": "smtp.example.com", "CAFF_SMTP_FROM": "nope"},
			wantErr: "CAFF_SMTP_FROM",
		},
		{
			name:    "bounce host without port",
			env:     map[string]string{"CAFF_BOUNCE_IMAP_HOST": "imap.example.com"},
			wantErr: "CAFF_BOUNCE_IMAP_PORT",
		},
		{
			name:    "turnstile site key without secret",
			env:     map[string]string{"CAFF_TURNSTILE_SITE_KEY": "1x00000000000000000000AA"},
			wantErr: "CAFF_TURNSTILE_SECRET",
		},
		{
			name:    "turnstile secret without site key",
			env:     map[string]string{"CAFF_TURNSTILE_SECRET": "1x0000000000000000000000000000000AA"},
			wantErr: "CAFF_TURNSTILE_SITE_KEY",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := validEnv()
			for k, v := range tt.env {
				env[k] = v
			}
			_, err := LoadFrom(lookupFrom(env))
			if err == nil {
				t.Fatal("LoadFrom() succeeded, want an error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error %q does not name %s", err, tt.wantErr)
			}
		})
	}
}

// TestSecretNeverRenders guards the rule in S6/F12.2: a secret must not be
// printable by any format verb a log line might use.
func TestSecretNeverRenders(t *testing.T) {
	const plaintext = "s3cret-that-must-not-escape"
	s := Secret(plaintext)

	for _, got := range []string{
		s.String(),
		s.GoString(),
		s.LogValue().String(),
	} {
		if strings.Contains(got, plaintext) {
			t.Fatalf("rendered secret contains the value: %q", got)
		}
	}
}

// TestLoadFromErrorNeverEchoesTheKey checks the error path specifically: a
// malformed key must be reported without quoting it.
func TestLoadFromErrorNeverEchoesTheKey(t *testing.T) {
	const badKey = "deadbeefdeadbeefdeadbeefdeadbeef-not-a-key"
	env := validEnv()
	env["CAFF_DB_KEY"] = badKey

	_, err := LoadFrom(lookupFrom(env))
	if err == nil {
		t.Fatal("LoadFrom() succeeded, want an error")
	}
	if strings.Contains(err.Error(), badKey) {
		t.Fatalf("error leaks the key: %q", err)
	}
}

// TestSMTPFromKeepsDisplayNameAndRejectsInjection pins two things that M7 will
// otherwise undo: F10.4 requires the business display name on the From header,
// and a newline in any mailbox value is a header-injection attempt that must
// fail at startup rather than reach the SMTP dialogue.
func TestSMTPFromKeepsDisplayNameAndRejectsInjection(t *testing.T) {
	const displayName = "Acme Welding Pty Ltd"

	t.Run("display name survives", func(t *testing.T) {
		env := validEnv()
		env["CAFF_SMTP_HOST"] = "smtp.example.com"
		env["CAFF_SMTP_PORT"] = "587"
		env["CAFF_SMTP_USER"] = "invoices@example.com"
		env["CAFF_SMTP_PASS"] = "placeholder-smtp-password" // synthetic test value
		env["CAFF_SMTP_FROM"] = displayName + " <invoices@example.com>"

		cfg, err := LoadFrom(lookupFrom(env))
		if err != nil {
			t.Fatalf("LoadFrom() error = %v", err)
		}
		if !strings.Contains(cfg.SMTP.From, displayName) {
			t.Fatalf("SMTP.From = %q, dropped the display name required by F10.4", cfg.SMTP.From)
		}
		if !strings.Contains(cfg.SMTP.From, "invoices@example.com") {
			t.Fatalf("SMTP.From = %q, lost the address", cfg.SMTP.From)
		}
	})

	for _, tc := range []struct {
		name string
		from string
	}{
		{"crlf in display name", "Acme\r\nBcc: victim@example.com <invoices@example.com>"},
		{"crlf after address", "Acme <invoices@example.com>\r\nBcc: victim@example.com"},
		{"bare newline", "Acme\nWelding <invoices@example.com>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := validEnv()
			env["CAFF_SMTP_HOST"] = "smtp.example.com"
			env["CAFF_SMTP_PORT"] = "587"
			env["CAFF_SMTP_USER"] = "invoices@example.com"
			env["CAFF_SMTP_PASS"] = "placeholder-smtp-password" // synthetic test value
			env["CAFF_SMTP_FROM"] = tc.from

			_, err := LoadFrom(lookupFrom(env))
			if err == nil {
				t.Fatalf("LoadFrom() accepted a header-injection From value %q", tc.from)
			}
			if !strings.Contains(err.Error(), "CAFF_SMTP_FROM") {
				t.Fatalf("error does not name CAFF_SMTP_FROM: %v", err)
			}
		})
	}
}
