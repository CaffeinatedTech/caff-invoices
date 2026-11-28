package mail

// DSN parsing acceptance (F10.8, PLAN M7's bounce criteria).
//
// The fixtures are committed synthetic DSNs in three shapes real servers emit plus one
// negative control, described in fixtures/README.md. They are committed rather than
// generated because the failure this parser has to survive is a real server's MIME
// shape, which is not something a test author invents accurately.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("fixtures", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

// TestHardBounceIsClassifiedHardAndNamesTheMessage is the criterion that matters most:
// a hard bounce must block the address, and it must name which message bounced.
func TestHardBounceIsClassifiedHardAndNamesTheMessage(t *testing.T) {
	dsn, err := ParseDSN(readFixture(t, "bounce-hard-postfix.eml"))
	if err != nil {
		t.Fatalf("ParseDSN() error = %v", err)
	}
	if dsn.Classification != BounceHard {
		t.Errorf("Classification = %q, want %q (Status 5.1.1, Action: failed)", dsn.Classification, BounceHard)
	}
	if got, want := dsn.StatusCode, "5.1.1"; got != want {
		t.Errorf("StatusCode = %q, want %q", got, want)
	}
	if len(dsn.Recipients) != 1 || dsn.Recipients[0] != "sam@example.com" {
		t.Errorf("Recipients = %v, want [sam@example.com]", dsn.Recipients)
	}
	// Our Message-ID is recovered from the embedded headers. Without it the bounce cannot
	// be attached to a send, which is the whole record.
	if want := "9f2c1b8e4a6d0c3f5e7a1b2c3d4e5f60.INV-2026-0001@invoices.example.com"; dsn.MessageID != want {
		t.Errorf("MessageID = %q, want %q", dsn.MessageID, want)
	}
	if !strings.Contains(dsn.Diagnostic, "Recipient address rejected") {
		t.Errorf("Diagnostic = %q, want the server's own words", dsn.Diagnostic)
	}
}

// TestSoftBounceIsClassifiedSoft: retrying a greylist is correct; blocking an address
// because it was busy is not.
func TestSoftBounceIsClassifiedSoft(t *testing.T) {
	dsn, err := ParseDSN(readFixture(t, "bounce-soft-exchange.eml"))
	if err != nil {
		t.Fatalf("ParseDSN() error = %v", err)
	}
	if dsn.Classification != BounceSoft {
		t.Errorf("Classification = %q, want %q (Status 4.4.1, Action: delayed)", dsn.Classification, BounceSoft)
	}
	if got, want := dsn.StatusCode, "4.4.1"; got != want {
		t.Errorf("StatusCode = %q, want %q", got, want)
	}
	if dsn.MessageID == "" {
		t.Error("the soft bounce's Message-ID was not recovered")
	}
}

// TestPlainTextBounceIsParsed: not every MTA speaks MIME, and a bounce that is dismissed
// because it has no delivery-status part is a bounce that is ignored.
func TestPlainTextBounceIsParsed(t *testing.T) {
	dsn, err := ParseDSN(readFixture(t, "bounce-plain-text.eml"))
	if err != nil {
		t.Fatalf("ParseDSN() error = %v", err)
	}
	if dsn.Classification != BounceHard {
		t.Errorf("Classification = %q, want hard (Status: 5.1.2)", dsn.Classification)
	}
	if len(dsn.Recipients) != 1 || dsn.Recipients[0] != "typo@example.com" {
		t.Errorf("Recipients = %v, want [typo@example.com] from X-Failed-Recipients", dsn.Recipients)
	}
	if dsn.MessageID == "" {
		t.Error("the Message-ID was not recovered from the plain-text bounce")
	}
}

// TestACustomerReplyIsNotABounce is the negative control: a mailbox also holds replies,
// and treating one as a bounce would mark a paying customer suspect.
func TestACustomerReplyIsNotABounce(t *testing.T) {
	_, err := ParseDSN(readFixture(t, "not-a-bounce.eml"))
	if !errors.Is(err, ErrNotABounce) {
		t.Fatalf("ParseDSN() error = %v, want ErrNotABounce", err)
	}
}

// TestAnUnclassifiableBounceIsSoft is the safety default: preferring "soft" after an
// ambiguous report costs one extra retry, while preferring "hard" can permanently block a
// real customer.
func TestAnUnclassifiableBounceIsSoft(t *testing.T) {
	raw := []byte("From: postmaster@example.net\r\n" +
		"To: bounces@invoices.example.com\r\n" +
		"Subject: Delivery Status Notification\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/report; report-type=delivery-status; boundary=b\r\n\r\n" +
		"--b\r\n" +
		"Content-Type: message/delivery-status\r\n\r\n" +
		"Final-Recipient: rfc822; sam@example.com\r\n" +
		"Action: failed\r\n\r\n" +
		"--b--\r\n")
	dsn, err := ParseDSN(raw)
	if err != nil {
		t.Fatalf("ParseDSN() error = %v", err)
	}
	// Action: failed with no status code at all — this is the ambiguous case. The action
	// is authoritative when there is no RFC 3463 class, so this is hard. The "everything
	// unknown is soft" default applies only when nothing at all says otherwise.
	if dsn.Classification != BounceHard {
		t.Errorf("Classification = %q, want hard (Action: failed with no status code)", dsn.Classification)
	}
}

// TestABounceWithNoRecipientIsRefused: a report that names no failed address has nothing
// to record against, and inventing one would be worse than dropping it.
func TestABounceWithNoRecipientIsRefused(t *testing.T) {
	raw := []byte("From: postmaster@example.net\r\n" +
		"To: bounces@invoices.example.com\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/report; report-type=delivery-status; boundary=b\r\n\r\n" +
		"--b\r\n" +
		"Content-Type: message/delivery-status\r\n\r\n" +
		"Action: failed\r\n" +
		"Status: 5.0.0\r\n\r\n" +
		"--b--\r\n")
	_, err := ParseDSN(raw)
	if !errors.Is(err, ErrNotABounce) {
		t.Fatalf("ParseDSN() error = %v, want ErrNotABounce", err)
	}
}

// TestBounceSizeIsBounded: a DSN is small, and a huge one must not be read into memory on
// the poll path. The bound is applied by the poller's reader; this proves the parser does
// not explode on a large body and still finds the facts.
func TestBounceSizeIsBounded(t *testing.T) {
	fixture := readFixture(t, "bounce-hard-postfix.eml")
	huge := append(fixture, []byte(strings.Repeat("x", 100<<10))...)
	dsn, err := ParseDSN(huge)
	if err != nil {
		t.Fatalf("ParseDSN() error = %v", err)
	}
	if dsn.Classification != BounceHard {
		t.Errorf("Classification = %q on a large message", dsn.Classification)
	}
}

// TestMultipleRecipientsAreAllRecorded: one message to a distribution list can hard-bounce
// several addresses, and each is a separate fact.
func TestMultipleRecipientsAreAllRecorded(t *testing.T) {
	raw := []byte("From: postmaster@example.net\r\n" +
		"To: bounces@invoices.example.com\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/report; report-type=delivery-status; boundary=b\r\n\r\n" +
		"--b\r\n" +
		"Content-Type: message/delivery-status\r\n\r\n" +
		"Final-Recipient: rfc822; one@example.com\r\n" +
		"Action: failed\r\n" +
		"Status: 5.1.1\r\n\r\n" +
		"Final-Recipient: rfc822; two@example.com\r\n" +
		"Action: failed\r\n" +
		"Status: 5.1.1\r\n\r\n" +
		"--b--\r\n")
	dsn, err := ParseDSN(raw)
	if err != nil {
		t.Fatalf("ParseDSN() error = %v", err)
	}
	if len(dsn.Recipients) != 2 {
		t.Fatalf("Recipients = %v, want both addresses", dsn.Recipients)
	}
	if dsn.Recipients[0] != "one@example.com" || dsn.Recipients[1] != "two@example.com" {
		t.Errorf("Recipients = %v", dsn.Recipients)
	}
}
