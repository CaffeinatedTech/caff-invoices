package invoice

import "time"

// sydney is the zone every date rule in this package is expressed in. The
// business is in New South Wales, so "the invoice issued on 30 June" means 30
// June in Sydney — not in UTC, and not in whatever zone the container runs in.
//
// It is resolved once at package init from the embedded IANA database that
// cmd/caff-invoices pulls in via `time/tzdata`; a distroless image has no
// /usr/share/zoneinfo. The fallback is a fixed +10:00, which is wrong during
// daylight saving (October to April) and therefore a last resort: a test asserts
// the zone actually loaded from the database.
var sydney = func() *time.Location {
	loc, err := time.LoadLocation("Australia/Sydney")
	if err != nil {
		return time.FixedZone("AEST", 10*60*60)
	}
	return loc
}()

// Location returns the business timezone, so callers that store calendar dates
// parse them in the same zone the rules are expressed in. It is exported because
// internal/store writes issue_date rows and must not re-derive a fallback zone of
// its own: two zones for one business is how a 30 June invoice becomes a 1 July
// invoice.
func Location() *time.Location { return sydney }
