# Dependency audit (S12)

Every dependency this module takes directly, with the one-line justification S12 requires
("stdlib cannot do X"), the version it is pinned to, and what it would take to remove it.
`govulncheck ./...` reports **No vulnerabilities found** against this tree (2026-11-29, Go
1.27.4, `golang.org/x/vuln` v1.10.0).

| Module | Version | Why it is here (stdlib cannot…) | Notes |
|---|---|---|---|
| `github.com/ncruces/go-sqlite3` | v0.38.1 | the stdlib has no SQLite driver, and the chosen encryption VFS (`vfs/adiantum`) is part of this module — ADR-002 | pure Go (WASM), no CGO; the whole stack's `CGO_ENABLED=0` claim rests on it |
| `github.com/phpdave11/gofpdf` | v1.4.3 | the stdlib has no PDF writer — ADR-003 | root package imports only stdlib; two determinism fixes and an astral-plane guard in `internal/pdf` are load-bearing |
| `github.com/dslipak/pdf` | v0.0.2 | the stdlib has no PDF *reader* — ADR-015 | maintained fork of `rsc.io/pdf` (which panics on a real statement); imports only stdlib |
| `github.com/wneessen/go-mail` | v0.8.2 | the stdlib's `net/smtp` is frozen and has no STARTTLS policy, no AUTH beyond PLAIN, and no MIME construction — ADR-013 | the message is asserted on serialised bytes, not struct fields |
| `github.com/emersion/go-imap/v2` | v2.0.0-beta.9 | the stdlib has no IMAP client, and F10.8 polls a mailbox for DSNs — ADR-013 | **a beta tag**; the only dependency not at a stable release. See the risk note below |
| `golang.org/x/crypto` | v0.59.0 | `crypto/argon2` is not in the stdlib and the language has no equivalent KDF — F1.2 | used for Argon2id only |
| `golang.org/x/term` | v0.48.0 | the stdlib cannot read a password from a TTY without echoing it — F1.4 | `bootstrap-admin` uses it for the interactive case |
| `golang.org/x/net` | v0.62.0 | the stdlib has no HTML **parser** (only an escaper and a template engine), and M14's nested-form defect could only be caught by parsing a rendered page the way a browser does | **test-only** (`internal/web/template_structure_test.go`); it does not appear in any non-test import |

Transitive modules (30) are all pulled by the seven above; none is imported directly by this
project's code. `go.sum` pins every one, and `go mod verify` is part of the fresh-clone gate.

## The one risk worth stating

`emersion/go-imap/v2` is at a **beta** version. S12 wants exact pins and a justification, and
it has both, but a pre-release tag is a different risk from a stable one: its API may change
between beta versions, so upgrading is not a `go get -u` away. The mitigation is scope: the
IMAP client is used by one file (`internal/mail/poller.go`) behind a `bounceFetcher` interface,
and the offline test suite drives a **fake** mailbox — so a beta breaking change is a
compile error in one file, not a behavioural change across the app. The upgrade path if the
fork is abandoned is a different IMAP client behind the same interface, or polling a local
mail-to-DSN pipe; neither touches the rest of the system.

## What is deliberately NOT a dependency

- **No router.** `net/http` 1.22 method+pattern routing covers every route here.
- **No templating library.** `html/template` with `//go:embed`.
- **No migration library.** Embedded `.sql` applied in order, `PRAGMA user_version` in
  lockstep (`internal/store/migrate.go`).
- **No ORM or query builder.** Handwritten SQL, parameterised, with allow-listed
  `ORDER BY` columns.
- **No Node runtime.** Tailwind is a build-time CLI whose output is committed; HTMX is
  vendored and served locally.
- **No time library.** `time` plus the embedded IANA database via `time/tzdata`.
