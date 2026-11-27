package invoice

import (
	"fmt"
	"strconv"
	"strings"
)

// NumberLayout is the default invoice-number template: INV-2026-0042 (F4.8).
const NumberLayout = "INV-{year}-{seq}"

// seqMinWidth is the minimum number of digits {seq} is padded to. It is a
// minimum, not a cap: sequence 10000 renders INV-2026-10000 and is never
// truncated, because truncating a sequence number would create a duplicate
// invoice number (F4.8).
const seqMinWidth = 4

// RecurringPrefix is prepended to the whole rendered number for an invoice
// generated from a recurring template (F11.3): the next sequence number renders
// INV-2026-0042, so the recurring invoice is RINV-2026-0042, and the following
// manual invoice is INV-2026-0043.
const RecurringPrefix = "R"

// FormatNumber renders the invoice number for a calendar year and a sequence
// number. The year is the calendar year of the issue date, not the financial
// year (F4.8, ADR-007); it is decoration and may repeat, because uniqueness
// comes from seq alone.
//
// The template is validated rather than trusted: an unknown placeholder would
// render literally into a legal invoice number, so an error here is the only
// safe outcome. Both placeholders are optional individually but {seq} is
// required — a template without it would give every invoice the same number.
func FormatNumber(template string, year int, seq int64) (string, error) {
	if err := ValidateTemplate(template); err != nil {
		return "", err
	}
	if year < 1 || year > 9999 {
		return "", fmt.Errorf("invoice: year %d is not a four-digit calendar year", year)
	}
	if seq < 1 {
		return "", fmt.Errorf("invoice: sequence %d must be 1 or greater", seq)
	}
	return render(template, year, seq), nil
}

// ValidateTemplate reports whether a template is usable. It is called when the
// allocator is constructed, so a bad CAFF_INVOICE_TEMPLATE fails at startup
// rather than at the moment an invoice must be issued.
func ValidateTemplate(template string) error {
	if template == "" {
		return fmt.Errorf("invoice: number template is empty")
	}
	if !strings.Contains(template, "{seq}") {
		return fmt.Errorf("invoice: number template %q must contain {seq}", template)
	}
	rest := strings.NewReplacer("{year}", "", "{seq}", "").Replace(template)
	if strings.ContainsAny(rest, "{}") {
		return fmt.Errorf("invoice: number template %q may only use {year} and {seq}", template)
	}
	return nil
}

// render substitutes the placeholders. It is the only place a number is built,
// so the allocator and the tests cannot disagree about padding.
func render(template string, year int, seq int64) string {
	return strings.NewReplacer(
		"{year}", strconv.Itoa(year),
		"{seq}", padSeq(seq),
	).Replace(template)
}

// padSeq zero-pads a sequence number to seqMinWidth digits and leaves a longer
// one alone.
func padSeq(seq int64) string {
	s := strconv.FormatInt(seq, 10)
	for len(s) < seqMinWidth {
		s = "0" + s
	}
	return s
}
