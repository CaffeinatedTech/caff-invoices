package config

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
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
		// A PayID is a phone number, an email address or an ABN, so its shape is not
		// validated — but a value that would break the field it is printed in is.
		{"payid with a newline", "CAFF_PAYID", "0400 000 000\nBSB 000-000"},
		{"payid with a tab", "CAFF_PAYID", "0400\t000"},
		{"payid with double spaces", "CAFF_PAYID", "0400  000"},
		{"payid too long", "CAFF_PAYID", "0400000000040000000000400000000004000000000040000000000400000000004000000000"},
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
			// The owner uses a phone number. Nothing may assume an email address.
			name: "payid as a phone number",
			env:  map[string]string{"CAFF_PAYID": "0466 321 234"},
			check: func(t *testing.T, cfg Config) {
				if cfg.Bank.PayID != "0466 321 234" {
					t.Errorf("Bank.PayID = %q, want the phone number verbatim", cfg.Bank.PayID)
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

// TestBankIdentifiersAreNeverEchoed guards AGENTS.md non-negotiable 6 for the two
// values that are half of a bank account. The realistic trigger is not an
// attacker: it is the owner mistyping their own account number, which puts a real
// (if wrong) number into stderr and therefore into the container log.
func TestBankIdentifiersAreNeverEchoed(t *testing.T) {
	const (
		realisticAccount = "12345678901" // 11 digits: one too many
		realisticBSB     = "063-1X1"     // a typo in a real BSB
	)

	for _, tc := range []struct {
		name  string
		key   string
		value string
	}{
		{"account no too long", "CAFF_ACCOUNT_NO", realisticAccount},
		{"account no not numeric", "CAFF_ACCOUNT_NO", "12345x"},
		{"bsb malformed", "CAFF_BSB", realisticBSB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := validEnv()
			env[tc.key] = tc.value

			_, err := LoadFrom(lookupFrom(env))
			if err == nil {
				t.Fatalf("LoadFrom() accepted %s=%q", tc.key, tc.value)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.key) {
				t.Errorf("error does not name %s: %v", tc.key, err)
			}
			if strings.Contains(msg, tc.value) {
				t.Fatalf("error echoes the bank identifier: %q", msg)
			}
		})
	}
}

// TestBaseURLIsNormalised pins the case-sensitivity trap found in review: the
// validator accepts `HTTPS://…` because url.Parse lowercases the scheme, but the
// header layer tests a case-sensitive `https://` prefix to decide whether to send
// HSTS. Returning the operator's original string silently dropped HSTS for a
// value that had just been declared valid.
func TestBaseURLIsNormalised(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://invoices.example.com", "https://invoices.example.com"},
		{"https://invoices.example.com/", "https://invoices.example.com"},
		{"HTTPS://invoices.example.com", "https://invoices.example.com"},
		{"Https://Invoices.Example.COM/", "https://invoices.example.com"},
		{"http://localhost:8080", "http://localhost:8080"},
	} {
		t.Run(tc.in, func(t *testing.T) {
			env := validEnv()
			env["CAFF_BASE_URL"] = tc.in

			cfg, err := LoadFrom(lookupFrom(env))
			if err != nil {
				t.Fatalf("LoadFrom() error = %v", err)
			}
			if cfg.BaseURL != tc.want {
				t.Errorf("BaseURL = %q, want %q", cfg.BaseURL, tc.want)
			}
		})
	}

	// An origin with a path or embedded credentials is not an origin. Reject it
	// rather than quietly truncating, because a truncated BaseURL changes what
	// the CSRF origin check compares against.
	for _, in := range []string{
		"https://invoices.example.com/app",
		"https://invoices.example.com?x=1",
		"https://user:pass@invoices.example.com",
	} {
		env := validEnv()
		env["CAFF_BASE_URL"] = in
		if _, err := LoadFrom(lookupFrom(env)); err == nil {
			t.Errorf("LoadFrom() accepted non-origin BaseURL %q", in)
		}
	}
}

// TestSecretsAreNotTrimmed pins a class of bug that only shows up in production:
// a credential with a significant leading or trailing space is silently altered
// by a global TrimSpace, and the resulting auth failure looks like a wrong
// password rather than a config bug. Paths and addresses are still trimmed,
// because there the newline accident is more likely than a significant space.
func TestSecretsAreNotTrimmed(t *testing.T) {
	const padded = "  correct horse battery staple  "

	env := validEnv()
	env["CAFF_SMTP_HOST"] = "smtp.example.com"
	env["CAFF_SMTP_PORT"] = "587"
	env["CAFF_SMTP_USER"] = "invoices@example.com"
	env["CAFF_SMTP_PASS"] = padded
	env["CAFF_SMTP_FROM"] = "Acme Welding <invoices@example.com>"

	cfg, err := LoadFrom(lookupFrom(env))
	if err != nil {
		t.Fatalf("LoadFrom() error = %v", err)
	}
	if got := string(cfg.SMTP.Pass); got != padded {
		t.Errorf("SMTP.Pass = %q, want the value preserved exactly", got)
	}

	// A whitespace-only secret is still "not set", so it cannot satisfy a
	// required credential by accident.
	env["CAFF_SMTP_PASS"] = "   "
	if _, err := LoadFrom(lookupFrom(env)); err == nil {
		t.Error("LoadFrom() accepted a whitespace-only password")
	} else if !strings.Contains(err.Error(), "CAFF_SMTP_PASS") {
		t.Errorf("error does not name CAFF_SMTP_PASS: %v", err)
	}

	// A trailing newline in the key (the classic env-file accident) must not make
	// the key malformed, because it is hex and the newline is not part of it.
	keyEnv := validEnv()
	keyEnv["CAFF_DB_KEY"] = "ab" + strings.Repeat("cd", 31) + "\n"
	if _, err := LoadFrom(lookupFrom(keyEnv)); err != nil {
		t.Errorf("a trailing newline made the key invalid: %v", err)
	}
}

// TestKeyBytesDecodesBothForms pins the seam the store is handed. Config
// validates the key as 64 hex characters or 44 base64 characters, so both must
// decode to the same 32 bytes; a store given the wrong length refuses to open at
// all, which would look like a wrong key in production.
func TestKeyBytesDecodesBothForms(t *testing.T) {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i)
	}
	hexForm := hex.EncodeToString(raw)
	b64Form := base64.StdEncoding.EncodeToString(raw)

	for name, value := range map[string]string{"hex": hexForm, "base64": b64Form} {
		t.Run(name, func(t *testing.T) {
			env := validEnv()
			env["CAFF_DB_KEY"] = value
			cfg, err := LoadFrom(lookupFrom(env))
			if err != nil {
				t.Fatalf("LoadFrom() error = %v", err)
			}
			got, err := cfg.KeyBytes()
			if err != nil {
				t.Fatalf("KeyBytes() error = %v", err)
			}
			if !bytes.Equal(got, raw) {
				t.Errorf("KeyBytes() = %x, want %x", got, raw)
			}
		})
	}
}

// TestArgon2Configuration covers F1.2's cost as configuration: defaults are
// usable, weaker-than-minimum values fail startup rather than being accepted, and
// absurd values are refused.
func TestArgon2Configuration(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		cfg, err := LoadFrom(lookupFrom(validEnv()))
		if err != nil {
			t.Fatalf("LoadFrom() error = %v", err)
		}
		if cfg.Argon2.MemoryKiB < 19*1024 || cfg.Argon2.Time < 2 || cfg.Argon2.Parallelism < 1 {
			t.Errorf("Argon2 defaults = %+v, want at least the RFC 9106 minimums", cfg.Argon2)
		}
	})

	t.Run("override", func(t *testing.T) {
		env := validEnv()
		env["CAFF_ARGON2_MEMORY_KIB"] = "32768"
		env["CAFF_ARGON2_TIME"] = "4"
		env["CAFF_ARGON2_PARALLELISM"] = "3"
		cfg, err := LoadFrom(lookupFrom(env))
		if err != nil {
			t.Fatalf("LoadFrom() error = %v", err)
		}
		if cfg.Argon2.MemoryKiB != 32768 || cfg.Argon2.Time != 4 || cfg.Argon2.Parallelism != 3 {
			t.Errorf("Argon2 = %+v, want the configured values", cfg.Argon2)
		}
	})

	t.Run("too weak is a startup error", func(t *testing.T) {
		for _, tc := range []struct{ name, value string }{
			{"CAFF_ARGON2_MEMORY_KIB", "1024"},
			{"CAFF_ARGON2_TIME", "1"},
			{"CAFF_ARGON2_PARALLELISM", "0"},
		} {
			env := validEnv()
			env[tc.name] = tc.value
			if _, err := LoadFrom(lookupFrom(env)); err == nil {
				t.Errorf("%s = %s accepted, want a startup error", tc.name, tc.value)
			} else if !strings.Contains(err.Error(), tc.name) {
				t.Errorf("error = %v, want it to name %s", err, tc.name)
			}
		}
	})

	t.Run("absurd is refused", func(t *testing.T) {
		env := validEnv()
		env["CAFF_ARGON2_MEMORY_KIB"] = "999999999"
		if _, err := LoadFrom(lookupFrom(env)); err == nil {
			t.Error("an absurd memory cost was accepted")
		}
	})
}

// TestLogLevelIsAClosedList: the value decides what is written down, so a typo must be a
// startup error rather than a level nobody anticipated. The debug path exists for M13's log
// redaction drill — and the drill's first run proved why the distinction matters: with the
// level hardcoded to info, the run produced zero debug lines and reported PASS.
func TestLogLevelIsAClosedList(t *testing.T) {
	base := validEnv()
	for _, tc := range []struct {
		value string
		want  string
		set   bool
		err   bool
	}{
		{set: false, want: "info"},
		{value: "", want: "info", set: true},
		{value: "info", want: "info", set: true},
		{value: "DEBUG", want: "debug", set: true},
		{value: "Debug", want: "debug", set: true},
		{value: "debug", want: "debug", set: true},
		{value: "warn", err: true, set: true},
		{value: "trace", err: true, set: true},
		{value: "1", err: true, set: true},
	} {
		env := base
		if tc.set {
			env[envLogLevel] = tc.value
		}
		cfg, err := LoadFrom(lookupFrom(env))
		if tc.err {
			if err == nil {
				t.Errorf("CAFF_LOG_LEVEL=%q was accepted; want a startup error", tc.value)
			} else if !strings.Contains(err.Error(), envLogLevel) {
				t.Errorf("CAFF_LOG_LEVEL=%q: error %q does not name the variable", tc.value, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("CAFF_LOG_LEVEL=%q: unexpected error %v", tc.value, err)
			continue
		}
		if cfg.LogLevel != tc.want {
			t.Errorf("CAFF_LOG_LEVEL=%q -> %q, want %q", tc.value, cfg.LogLevel, tc.want)
		}
	}
}

// TestStatementGraceIsConfigurable is M14's F12.8 fix. The requirement says "a configurable
// grace period (default 7 days)" and the first version hardcoded a const, so the default was
// honoured and the configurability was not.
func TestStatementGraceIsConfigurable(t *testing.T) {
	// The default when unset.
	cfg, err := LoadFrom(lookupFrom(validEnv()))
	if err != nil {
		t.Fatalf("LoadFrom() error = %v", err)
	}
	if cfg.StatementGrace != 7*24*time.Hour {
		t.Errorf("default StatementGrace = %v, want 168h", cfg.StatementGrace)
	}

	// An explicit value is honoured.
	env := validEnv()
	env["CAFF_STATEMENT_GRACE"] = "24h"
	cfg, err = LoadFrom(lookupFrom(env))
	if err != nil {
		t.Fatalf("LoadFrom() error = %v", err)
	}
	if cfg.StatementGrace != 24*time.Hour {
		t.Errorf("StatementGrace = %v, want 24h", cfg.StatementGrace)
	}

	// A nonsense value is a startup error naming the variable, not a silent default.
	env["CAFF_STATEMENT_GRACE"] = "a week"
	if _, err := LoadFrom(lookupFrom(env)); err == nil {
		t.Error("a malformed CAFF_STATEMENT_GRACE was accepted")
	} else if !strings.Contains(err.Error(), "CAFF_STATEMENT_GRACE") {
		t.Errorf("the error does not name the variable: %v", err)
	}
}

// TestADataDirMustBeAbsolute is M14: a relative CAFF_DATA_DIR builds a `file:` DSN that SQLite
// resolves against `/`, so `CAFF_DATA_DIR=data` silently addresses `/data`. A configuration
// mistake must be a startup error naming the variable (F12.1), not a database in the wrong
// place.
func TestADataDirMustBeAbsolute(t *testing.T) {
	env := validEnv()
	env["CAFF_DATA_DIR"] = "data"
	_, err := LoadFrom(lookupFrom(env))
	if err == nil {
		t.Fatal("a relative CAFF_DATA_DIR was accepted")
	}
	if !strings.Contains(err.Error(), "CAFF_DATA_DIR") {
		t.Errorf("the error does not name the variable: %v", err)
	}
	if !strings.Contains(err.Error(), "absolute") {
		t.Errorf("the error does not say what is wrong: %v", err)
	}

	// A single dot is relative too, and is the shape someone types when they mean "here".
	env["CAFF_DATA_DIR"] = "./data"
	if _, err := LoadFrom(lookupFrom(env)); err == nil {
		t.Fatal("a ./ data dir was accepted")
	}
}
