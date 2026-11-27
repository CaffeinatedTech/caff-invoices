I've read all the scoped source plus the spec sections and the review protocol. I could not execute commands in this role (no shell), so every finding below is anchored to specific source or to an existing test's assertions, with the exact command a supervisor must run to see it live.

```
# Review — M0 config trust boundary + HTTP surface

- Reviewer: adversarial review subagent (session 04d420b5), read-only
- Date: 2026-02-14
- Scope: `internal/config/`, `internal/web/`, `internal/health/`, `cmd/caff-invoices/*`, plus `web/embed.go` and `web/templates/` as the routing/渲染 surface they feed. Requirements: F12.1–F12.4, F12.7, S7, S8, S6, Q1, Q5; AGENTS.md env table and non-negotiables 6/12.
- Verdict: **PASS WITH FIXES** — the trust boundary is real and mostly well built; two `should-fix` items (F1, F2) must land with M1 because M1 is exactly the milestone that makes them dangerous.

**Method caveat, stated up front:** this reviewer had read-only file access and no shell, so no attack below was run against a live process. Findings are anchored to source lines and to the assertions of existing tests (which are themselves executable evidence of behaviour), and each carries the exact command a supervisor must run to observe it. I have not claimed an observed process output I did not see.

## Claims I verified independently

| Requirement | What the spec says | What I observed | Result |
|---|---|---|---|
| F12.1 | Env only, validated at startup, fail-fast error **naming the offending variable** | `LoadFrom` accumulates into `loader.errs` and `failf` prefixes every message with the variable name (`internal/config/config.go:208-212`); `TestLoadFromMissingRequired` and `TestLoadFromInvalidValues` assert the name appears in the error | PASS |
| F12.1 | A *blank* variable is not a value | `loader.get` trims and treats `""` as unset (`config.go:215-225`), so blank `CAFF_DATA_DIR` fails as missing — pinned by `TestLoadFromBlankRequiredIsMissing` | PASS |
| F12.2 | Never log passwords, session tokens, DB key, **or full bank details** | `Secret` with `String`/`GoString`/`LogValue` covers DB key, SMTP/IMAP passwords, Turnstile secret; `dbKey()` reports without echoing. **But** `accountNo()` echoes the submitted value — see F2 | **FAILED — F2** |
| F12.3 | `/healthz` does a decrypting read and returns non-zero when the key is wrong | Handler is wired to the `health.Checker` seam (`internal/web/health.go:28-45`), `serve` injects `health.NotConfigured{}` so M0 is honestly 503 (`cmd/caff-invoices/serve.go`). Status semantics correct | PASS (status) / **FAILED — F1** (body) |
| F12.3 | Health must not lie | `Cache-Control: no-store` is set (`health.go:38`) and asserted by `TestHealthzUnhealthyWithoutDatabase` | PASS |
| F12.4 | One binary, six subcommands | All six dispatch targets exist (`cmd/caff-invoices/main.go` map); the four not-yet-implemented ones load config and then refuse with a milestone name, exit 1 — `TestUnimplementedSubcommandsFailLoudly` | PASS |
| F12.7 | Graceful shutdown: stop accepting, drain in-flight | `httpSrv.Shutdown` on a **fresh** context with 15 s grace (`serve.go`), so a cancelled signal context does not abort draining | PASS |
| S7 | CSP w/o `unsafe-inline`, nosniff, no-referrer, DENY, HSTS behind TLS, **on every response incl. errors** | `securityHeaders` is the outermost layer of `middlewareChain` (`internal/web/middleware.go`), so 404/405/500 inherit it; `TestSecurityHeaders` checks `/`, `/healthz`, `/does-not-exist` | PASS, with the uppercase-scheme hole in F4 |
| S7 | All assets self-hosted | Only `/static/*` from the embedded FS; no CDN reference in `web/templates/layout.html` | PASS |
| S6 | All HTML via `html/template`, no string-built HTML | Pages render through `webassets.Renderer`; **but** `/static/` is served by `http.FileServerFS`, whose stdlib directory listing is string-built HTML — see F3 | PARTIAL — F3 |
| S8 | `X-Forwarded-*` trusted only when `TRUST_PROXY=true` | `cfg.TrustProxy` is parsed and validated (`config.go:182`) and **nothing anywhere reads it** — grep for `TrustProxy|X-Forwarded|X-Real-IP` finds only config and its tests. So S8 is currently unenforceable rather than violated | N/A at M0 — see Note N1 |
| Q1 | Works without JavaScript for reads | `handleHome` renders a full page, no HTMX dependency; `TestHomePageRenders` asserts server-rendered heading text in the body | PASS |
| Q5 | No unhandled 500 on expected validation failure | No form/input surface exists yet at M0; the one failure path (template error) returns a clean 500 with a generic body (`server.go` `handleHome`) | N/A at M0 |

## Findings

### F1 — `/healthz` reflects the checker's raw error string to an unauthenticated caller; a test pins that behaviour  [should-fix / P1]

- Requirement: F12.2, F12.3; AGENTS.md non-negotiable 6; `docs/reviews/README.md` M1 focus ("key never in a URI/log/error").
- Location: `internal/web/health.go:33-36` — `body = healthResponse{Status: "unhealthy", Error: err.Error()}`; pinned by `internal/web/server_test.go:88-98` (`TestHealthzReportsCheckerError` asserts the body contains `"wrong database key"`).
- Reproduction (supervisor must run, M0 behaviour first, then the M1 shape):

  ```
  # M0: the string is harmless today
  CAFF_DATA_DIR=/tmp/d CAFF_DB_KEY=$(printf 'ab%.0s' {1..32}) \
  CAFF_BASE_URL=https://invoices.example.com CAFF_BUSINESS_NAME='Acme Welding' \
  CAFF_BUSINESS_ABN='12 345 678 901' CAFF_BUSINESS_ADDRESS='1 Example St' \
  CAFF_BUSINESS_EMAIL=invoices@example.com CAFF_BUSINESS_PHONE='0400 000 000' \
  CAFF_BSB=000-000 CAFF_ACCOUNT_NO=000000 CAFF_ACCOUNT_NAME='Acme Welding' \
  CAFF_LISTEN_ADDR=127.0.0.1:18080 go run ./cmd/caff-invoices serve &
  curl -si http://127.0.0.1:18080/healthz        # 503, body carries the checker's text
  ```

  The M1 shape is already provable without the store: `TestHealthzReportsCheckerError` injects `errors.New("wrong database key")` and asserts it appears verbatim in the response body.
- Observed: the endpoint publishes whatever the `Checker` returns, to any anonymous caller. At M0 that is `"no database configured: the encrypted store arrives in M1"` — harmless. At M1 the checker is a decrypting read of the SQLite file, whose failure text is typically the driver's `file is not a database`, a **filesystem path**, or a cipher/PRAGMA string derived from the key.
- Expected: F12.3 asks for a status code, not a public diagnosis. `/healthz` should return a fixed reason (`{"status":"unhealthy"}`), with the detail logged at warn via the existing `logger` — the handler already has `s.logger`.
- Suggested direction: delete the `Error` field from the wire model (keep an unexported reason for the log), and change `TestHealthzReportsCheckerError` to assert the *reason is absent from the body and present in the log*. That single edit removes the M1 trap and is smaller than the code it replaces.

### F2 — a malformed account number is echoed verbatim into a startup error, i.e. into container logs  [should-fix / P1]

- Requirement: AGENTS.md non-negotiable 6 ("Never log or render … full bank account number"); F12.2.
- Location: `internal/config/config.go:495-507`:

  ```go
  if len(v) < 5 || len(v) > 10 || strings.Trim(v, "0123456789") != "" {
      l.failf(envAccountNo, "must be 5 to 10 digits, got %q", v)
  ```

- Reproduction:

  ```
  CAFF_ACCOUNT_NO=00000000000   # one digit too many — i.e. a real account number with a typo
  # with the rest of the valid env from F1, run:
  go run ./cmd/caff-invoices serve ; echo "exit=$?"
  ```

  Observed shape (from the `%q` verb at `config.go:503`): `caff-invoices serve: CAFF_ACCOUNT_NO: must be 5 to 10 digits, got "00000000000"` on stderr → container log. This is already exercised by `TestLoadFromInvalidValues` case `"account no too long"`, which only checks that the variable name appears, not that the value does not.
- Observed: the value is quoted back. The realistic trigger is an operator who mistypes their own account number (11 digits, or a stray space inside), which is precisely the value that must never reach a log.
- Expected: `must be 5 to 10 digits (got 11 characters)`. Same treatment for `CAFF_BSB` (`config.go:489` — 6–7 digits of a BSB, lower risk but same class) and for `CAFF_SMTP_FROM`/`CAFF_BOUNCE_IMAP_*` is already acceptable since an address is not a secret. Leave `CAFF_DB_KEY`, `CAFF_SMTP_PASS`, `CAFF_BOUNCE_IMAP_PASS`, `CAFF_TURNSTILE_SECRET` alone — they are correct today (verified: `dbKey()` reports without echoing; `secret()` never fails on content).
- Suggested direction: three-line change — report `len(v)` instead of `v`; add one test asserting the error for a too-long account number does **not** contain the digits.

### F3 — `/static/` serves a stdlib directory index and the embedded `web/static/README.md`  [note / P2]

- Requirement: S6 ("all HTML via `html/template`… no string-built HTML"), S7 posture of serving nothing unnecessary.
- Location: `internal/web/server.go:68` `mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(staticFS)))`, against `web/embed.go` `//go:embed static` — which embeds the whole directory, including `web/static/README.md`.
- Reproduction:

  ```
  curl -si http://127.0.0.1:18080/static/            # 200, HTML directory listing
  curl -si http://127.0.0.1:18080/static/README.md   # 200, text/markdown
  ```
- Observed: an index page listing `app.css`, `htmx.min.js`, `README.md`, rendered by `net/http`'s `dirList`, which is string-built HTML (it escapes properly, but S6 is explicit about the mechanism). `README.md` discloses the vendored-asset provenance table — not a secret, but it is build metadata on a public URL, and it is a file the route table author did not intend to publish.
- Expected: only the two assets the layout references are reachable, and no directory listing. 404 for both probes.
- Suggested direction: `//go:embed static/app.css static/htmx.min.js` and drop the `StripPrefix`+`FileServerFS` in favour of a two-entry `mux.HandleFunc("GET /static/{file}", …)` guarded by an allow-list map. That is *less* code than the FileServer and kills the S6 question outright. Alternatively wrap with `fs.Sub` + a handler that 404s any path whose `fs.Stat` says `IsDir()`.

### F4 — config accepts an uppercase-scheme base URL and the header layer then silently drops HSTS  [note / P2]

- Requirement: S7 ("HSTS when behind TLS").
- Location: `internal/config/config.go:333-346` rejects unless `u.Scheme == "http" || u.Scheme == "https"` — `url.Parse` lowercases the scheme, so `HTTPS://invoices.example.com` **passes** — but the returned value is `strings.TrimRight(v, "/")`, i.e. the operator's original casing. `internal/web/middleware.go` `securityHeaders` then does `hsts := strings.HasPrefix(cfg.BaseURL, "https://")` — case-sensitive, so no HSTS.
- Reproduction:

  ```
  CAFF_BASE_URL='HTTPS://invoices.example.com'   # rest of env valid
  curl -sI http://127.0.0.1:18080/ | grep -i strict-transport   # no output
  ```
- Observed: a value the validator declared valid produces a response the validator's intent says must carry HSTS. Two modules disagree about the same string.
- Expected: validation and use agree. One of: normalize by storing `u.Scheme + "://" + u.Host + u.EscapedPath()` from the parsed URL; or make the middleware case-insensitive.
- Suggested direction: normalizing on the parsed `url.URL` is the smaller fix and also settles the BaseURL-with-userinfo and BaseURL-with-path questions in one place. Worth adding a test in `TestLoadFromOptionals`: `CAFF_BASE_URL='HTTPS://Invoices.Example.com/'` → `cfg.BaseURL == "https://invoices.example.com"`.

### F5 — `loader.get` trims whitespace from *secrets*, silently altering a password  [note / P2]

- Requirement: F12.1 (a bad value fails loudly), M7 mail auth.
- Location: `internal/config/config.go:215-225` — `v = strings.TrimSpace(v)` for **every** variable, including `CAFF_SMTP_PASS`, `CAFF_BOUNCE_IMAP_PASS`, `CAFF_TURNSTILE_SECRET`, `CAFF_DB_KEY`.
- Reproduction: set `CAFF_SMTP_PASS=' s3cret '` (a `docker run -e` accident, or a YAML block scalar newline), then attempt auth at M7. There is no M0 observable beyond `cfg.SMTP.Pass` holding `s3cret` rather than ` s3cret `, which is visible in a unit test.
- Observed: a legitimate leading/trailing space in a credential is removed without a word. The failure will surface as `535 authentication failed` at M7, with a config that looks correct.
- Expected: trim for enum/path/URL-ish values, do **not** trim opaque secrets; a whitespace-only secret should fail the required check (keep that part).
- Suggested direction: pass a flag or add `secretRaw` used by `secret()` and `dbKey()`. Note it is *not* urgent because Stalwart secrets are usually alphanumeric — but the class of bug is exactly "the config looked right".

### F6 — the "do not append to a partial response" rule depends on a concrete type assertion, and the middleware comment states the reverse of the code  [note / P2]

- Location: `internal/web/middleware.go`, `recoverPanic`: `if sr, ok := w.(*statusRecorder); ok && sr.status != 0 { return }`; and the `middlewareChain` comment "logging is inside recovery so a recovered panic still produces one access-log line".
- Evidence: the chain actually built is `securityHeaders → requestID → requestLogger → recoverPanic → mux`, i.e. **logging wraps recovery**. That is the correct order (it is what produces the access line for a recovered panic), but the comment says the opposite, and the "don't append" rule works only because `w` happens to be `*statusRecorder`. If someone reorders the chain to match the comment, the assertion fails silently and `http.Error` is appended to a half-rendered page — the exact regression `TestRecoverPanicDoesNotAppendToAPartialResponse` exists to prevent, but that test calls `middlewareChain` (so it re-derives the order) rather than constructing the two layers independently.
- Observed: correctness is coupled to an ordering nobody has written down correctly, and the guard is a downcast rather than an interface.
- Expected: state the order in the comment correctly, and either give the recorder a small `status() int` interface that `recoverPanic` asserts, or set a `wroteHeader` bool through a `func() bool` closure passed to `recoverPanic`. Fixing the comment is the one-line version and worth doing regardless.

### F7 — a panic after the first write records `status=200` in the access log  [note / P2]

- Requirement: F12.2 (logs must be trustworthy for incident reading).
- Location: `internal/web/middleware.go` `statusRecorder`/`requestLogger` plus `TestRecoverPanicDoesNotAppendToAPartialResponse`, which asserts the recorded status is still `200`.
- Reproduction: any handler that writes then panics — the test's own `half` handler. The response a client receives is a truncated HTML page with a 200 status, and the access log line says `"status":200`. A separate `panic recovered` error line is emitted, so the event is not lost, but any log-derived error rate or uptime metric reports success for a broken page.
- Observed: 200 logged for a truncated response. Deliberate per the code comment (a 500 cannot be sent once headers are out), and the honest options are limited.
- Expected / suggested direction: log the panic case with an explicit field (`"truncated":true`) rather than a lying status, or bump the logged status to 500 in the recorder when `recoverPanic` sees `sr.status != 0` — the wire stays 200, the log tells the truth. Either is a two-line change; leaving it is acceptable if recorded in `PROGRESS.md`.

### F8 — test weaknesses: the traversal test passes for the wrong reason, no test covers the panic access-log line, one test is satisfied by deleting the feature  [note / P2]

- Location and evidence, each a test that would still pass if the behaviour it claims were broken:
  - `internal/web/server_test.go:236-246` `TestStaticPathTraversalIsRefused` asserts only `rec.Code != 200`. Go's `ServeMux` cleans the path and issues a **301** for `/static/../internal/…` (see `servemux121.go:121-132` `cleanPath` + `RedirectHandler`), so the test passes even if the redirect target were servable. It also never exercises the encoded forms (`%2e%2e`, `%2f`, `..%5c`), which is where a real traversal bug lives. Strengthen: assert `rec.Code == 404`, add `%2e%2e` and `%2f` cases, and assert the body contains no `package web`.
  - `internal/web/server_test.go:145-158` `TestNoHSTSWithoutTLS` asserts the header is **absent**; it would pass if HSTS support were deleted from the codebase entirely. It is only meaningful because `TestSecurityHeaders` asserts presence for https — acceptable, but the pair should be one table with `baseURL` as a column, which also gives a home for the F4 case.
  - No test asserts that a recovered panic produces exactly one access-log line. That is the property the `middlewareChain` comment claims, and the task's question 5. Add: buffer logger at Debug, panicking handler through `middlewareChain`, assert one `"msg":"http request"` line with `status:500` and one `"msg":"panic recovered"` line carrying the same `request_id`.
  - `internal/web/server_test.go:88-98` `TestHealthzReportsCheckerError` is the inverse case: it passes **only** while the F1 leak exists. Fixing F1 necessarily changes this test.

## Attacks I attempted and could NOT land

Required by the protocol; all verified from source rather than from a live process, which I state plainly.

- **Missing / blank / malformed `CAFF_DB_KEY` failing to stop `serve`.** `cmdServe` calls `config.Load()` before anything else and returns the joined error; `dbKey()` fails on missing, and `decodeKey` accepts only 32-byte hex or 32-byte base64 without echoing. `TestRunServeFailsWithoutDBKey` backs it. Fail-closed.
- **`CAFF_SMTP_PASS` reaching an error string.** `loader.secret()` never fails on content and `port`/`boolean`/`duration` errors only quote their own variable; `Secret` renders `[redacted]` via `String`, `GoString` and `LogValue`, so even a stray `%v`/`%+v`/`%#v` cannot print it. Confirmed by `TestSecretNeverRenders` **and** by reading the two `%+v`-free call sites.
- **CR/LF header injection through `CAFF_SMTP_FROM`.** `mailbox()` rejects `\r`, `\n`, `\x00` explicitly *and* runs `mail.ParseAddress`, which also rejects an address list; the raw value (display name intact, per F10.4) is what is stored, and `addr.String()` re-serialisation is deliberately avoided. Three injection shapes are pinned in `TestSMTPFromKeepsDisplayNameAndRejectsInjection`. Could not land.
- **A display name silently stripped, breaking F10.4 at M7.** `cfg.SMTP.From` keeps `Acme Welding Pty Ltd <invoices@example.com>` verbatim; `EnvelopeFrom` is the only field reduced to a bare address, and it is documented as such. Correct by design.
- **`CAFF_GST_REGISTERED=yes-please` / `CAFF_GST_REGISTERED=on` being read as true.** `strconv.ParseBool` rejects both, startup fails naming the variable (`TestLoadFromInvalidValues`). Note `ParseBool` *does* accept `1`/`t`/`T`/`TRUE` — permissive but not a defect.
- **`CAFF_SESSION_TTL=-1h` or `0s` producing a negative/zero lifetime.** `duration()` rejects `d <= 0` and names the variable. Pinned.
- **`CAFF_INVOICE_START=-5` or `0` seeding an invalid sequence.** `invoiceStart()` rejects `n < 1`. Pinned. (`9223372036854775807` is accepted — see N3.)
- **`CAFF_INVOICE_TEMPLATE` with an unknown placeholder rendering literally into a legal invoice number.** `invoiceTemplate()` requires `{seq}` and rejects any residual brace after substituting the two allowed tokens; falls back to the default. Pinned.
- **`CAFF_LISTEN_ADDR` with a service name (`:http`), no port, or a non-numeric port.** `SplitHostPort` + `Atoi` reject all three; the fallback is the default rather than the bad value.
- **`CAFF_DATA_DIR=/etc/passwd` writing outside the volume.** Config does not validate the path, but `os.MkdirAll("/etc/passwd", 0o700)` fails with `not a directory` and `serve` returns before listening — so it fails closed at the syscall boundary. Not validated in config, not exploitable (see N2 for the related footgun).
- **POST to a GET-only route returning 200.** Go 1.22+ `ServeMux` answers `405` with an `Allow` header for a method mismatch on an existing pattern (`net/http/server.go:2780-2784` in the toolchain in use). Registered as `GET /healthz`, `GET /{$}`, `GET /static/`.
- **HEAD returning a body.** The `GET` patterns match HEAD; `net/http` discards the body. Status/headers logged correctly.
- **`/static/../…` traversal reading a Go source file.** `ServeMux` cleans to a 301, then 404; even a matched path stays inside `fs.Sub(embeddedFS, "static")`, whose `fs.ValidPath` rejects `..`. Could not read `internal/web/server.go` — though see F3 for what *is* readable.
- **A panic escaping the recovery layer.** `recoverPanic` is inside `requestLogger`, which is inside `requestID`, which is inside `securityHeaders`; only `http.ErrAbortHandler` is deliberately re-panicked, which is the documented stdlib contract. `TestRecoverPanicReturns500` confirms a 500 with no panic value in the body.
- **Security headers skipped on an error path.** The header layer is outermost, so a 404 from the mux, a 405, and a 500 from `recoverPanic` all carry CSP/nosniff/DENY/no-referrer — asserted for 404 by `TestSecurityHeaders` and for the panic path by `TestRecoverPanicReturns500`.
- **Session cookie / token in the access log.** `requestLogger` logs method, path, status, bytes, duration and the server-generated request id only — no query string, no headers, no cookie. `TestRequestLogHidesTheQueryString` and `TestRequestLogNeverLogsHeaders` pin both.
- **A client-supplied `X-Request-ID` echoed back to forge log correlation.** `requestID` always overwrites with 128 bits of `crypto/rand` hex, ignoring the request header. Pinned by `TestRequestIDHeader`.
- **`version` requiring config (making a broken deploy impossible to identify).** `cmdVersion` never calls `config.Load` — the documented exception; it starts no listener, so it is not a fail-open.
- **An unimplemented subcommand exiting 0.** `migrate`, `bootstrap-admin`, `worker` all load config then return a wrapped `errNotImplemented` → exit 1. `TestUnimplementedSubcommandsFailLoudly` checks all three by name and asserts the milestone is named.
- **A very long URL / foreign `Host` crashing or redirecting off-origin.** No host pattern is registered, so `Host` is ignored; `FileServerFS` uses local path redirects. Neither lands anything, but see N4.

## Notes / observations (not defects)

- **N1 — S8 is unenforced because nothing reads `X-Forwarded-*` yet.** `TrustProxy` is parsed, validated and then unused across the whole repo. That is correct at M0 (no rate limiter exists to defeat), but the M2 reviewer must confirm the *first* consumer of `RemoteAddr` honours it. Leaving the flag in `Config` without a consumer is a small trap: a future handler might reach for `r.Header.Get("X-Forwarded-For")` directly. Worth a one-line comment on the field pointing at where the trusted-IP helper will live.
- **N2 — `CAFF_DATA_DIR` has no absolute-path or ownership check.** A relative value (`CAFF_DATA_DIR=data`) is accepted and `serve` would create state relative to the working directory — in a container with a read-only rootfs that is a startup failure at `MkdirAll` rather than a clear message. Also `os.MkdirAll` with `0o700` is a no-op on an existing directory, so a pre-created 0755 `/data` stays world-readable despite S11's minimisation posture. Neither is a defect for M0; both are cheap to tighten in M1 when the store starts trusting that path.
- **N3 — `CAFF_INVOICE_START` accepts any int64 ≥ 1**, including values past a `{seq}` width the formatter might not print. The M3 allocator review should state what happens at `math.MaxInt64`.
- **N4 — duplicate-slash forms are answered with a 301, not a 404** (`//healthz` → `/healthz`). Harmless here (no absolute redirect, no user data), but the M2 allow-list review in `docs/reviews/README.md` names "trailing slash" explicitly — the 301 will be the thing to re-check once auth middleware exists, because a `GET`-only redirect in front of a mutating route is exactly the shape that turns a POST into a data-losing GET.
- **N5 — `readTimeout` 15 s / `writeTimeout` 30 s with `ReadHeaderTimeout` 5 s** (`serve.go`) is a sane shape; `IdleTimeout` 60 s. `ErrorLog` is wired to the structured logger at Warn, so stdlib TLS/handler noise lands in the same stream.
- **N6 — `/healthz` healthy polls are logged at Debug and the serve logger is `LevelInfo`**, so in production a healthy poll produces no line at all while an unhealthy one is a Warn. Intended and commented; noting it because it means `docker logs` will show a steady warn line every 30 s for as long as M0 is deployed, which is honest but noisy on a real host.
- **N7 — `handleHome` renders to a buffer before writing**, so a template error is a clean 500 rather than half a page with a 200. This is the same class of care that F6/F7 are about, applied correctly on the handler side.

## Resolution (appended by the orchestrator)

| Finding | Resolution |
|---|---|
| F1 | |
| F2 | |
| F3 | |
| F4 | |
| F5 | |
| F6 | |
| F7 | |
| F8 | |
```

---

**Verdict: PASS WITH FIXES.** Nothing here blocks M1 from starting; two findings must land *inside* M1 because M1 is what makes them dangerous.

Findings — 2 × P1, 6 × P2:

- **F1 (P1)** `/healthz` reflects the checker's raw error to an anonymous caller, and `TestHealthzReportsCheckerError` pins the leak — harmless at M0, a DB-key/path disclosure the moment M1 wires the decrypting checker.
- **F2 (P1)** `CAFF_ACCOUNT_NO` validation echoes the submitted value into the startup error → container log, violating non-negotiable 6 ("never log … full bank account number") for the realistic mistyped-own-account case.
- **F3 (P2)** `/static/` serves a stdlib-built directory index and exposes the embedded `web/static/README.md`; an allow-list of two files is both smaller and S6-clean.
- **F4 (P2)** config accepts `HTTPS://…` (`url.Parse` lowercases the scheme) but stores the original casing, and `securityHeaders` does a case-sensitive `HasPrefix("https://")` — so a "valid" base URL silently disables HSTS.
- **F5 (P2)** `loader.get` `TrimSpace`s opaque secrets, silently altering a SMTP/IMAP password that will fail authentication at M7 with a config that looks correct.
- **F6 (P2)** the "don't append to a partial response" rule rides on a `*statusRecorder` type assertion, and the `middlewareChain` comment states the inverse of the actual order — a future reorder regresses silently.
- **F7 (P2)** a panic after the first write logs `status=200` for a truncated response; truthful logging (extra field or logged-status bump) is a two-line change.
- **F8 (P2)** `TestStaticPathTraversalIsRefused` passes on a 301 for the wrong reason and covers no encoded forms; no test asserts the recovered-panic access-log line; `TestNoHSTSWithoutTLS` is satisfied by deleting HSTS.

**Blocks M1?** No. F1 and F2 should be fixed as part of M1 before the store checker is injected — F1 is precisely the M1-review criterion "key never in a URI/log/error", and F2 is a live non-negotiable-6 violation today. F3's fix shrinks the route table, so it is cheaper to do than to defer.

**Test commands a supervisor must run** (I could not execute them): `go build ./... && go vet ./... && gofmt -l . && go test ./...`; then the F1/F3 probes from the report body against `CAFF_LISTEN_ADDR=127.0.0.1:18080`.
## Resolution (appended by the orchestrator, 2026-11-27)

Note on the report itself: this reviewer had file access but no shell, so its findings are
source-anchored rather than executed. Every one below was **reproduced by the
orchestrator** before being fixed; the reproduction command and observed output are given.

| Finding | Resolution |
|---|---|
| F1 — `/healthz` publishes the checker's raw error | **Confirmed and fixed.** Reproduced with `TestHealthzReportsCheckerError`, which asserted the leak. The `error` field is gone from the wire model; the handler now logs the reason at warn and returns `{"status":"unhealthy"}`. Docker and Coolify only need the status code. Test inverted to `TestHealthzHidesCheckerErrorFromTheWire`, which asserts the driver's text (`file is not a database: /var/lib/private/invoices.db`) appears in the **log** and **not** in the body. This was the highest-value finding of the review: at M1 the checker is a decrypting read, so the old code would have published a filesystem path and driver diagnostics to an unauthenticated caller. |
| F2 — a malformed account number is echoed into the log | **Confirmed and fixed.** `CAFF_ACCOUNT_NO=1234567890123` → `must be 5 to 10 digits, got "1234567890123"`. The realistic trigger is the owner mistyping their own account number, which puts a real number in the container log — a direct violation of AGENTS.md non-negotiable 6. Both the account number and the BSB now report their **length**, never their value. New test `TestBankIdentifiersAreNeverEchoed` covers both, including the non-numeric case. |
| F3 — `/static/` serves a directory listing and the embedded README | **Confirmed and fixed.** `/static/` returned 200 with a generated index; `/static/README.md` returned 200. The embed is narrowed to `*.js`/`*.css` (also closing the M0-container F3 finding) **and** `http.FileServerFS` is replaced by an exact-name handler, so there is no listing and no subdirectory. Re-verified: `/static/` 404, `/static/README.md` 404, `/static/htmx.LICENSE` 404, `/static/app.css` 200, `/static/htmx.min.js` 200. |
| F4 — uppercase scheme validates but silently drops HSTS | **Confirmed and fixed.** Reproduced: `CAFF_BASE_URL=HTTPS://…` → no `Strict-Transport-Security` header, while `https://…` → header present. `baseURL()` now normalises from the parsed URL (lowercased scheme and host, origin only) and rejects a path, query, fragment or credentials rather than truncating them — a truncated BaseURL would change what M2's CSRF origin check compares against. Test `TestBaseURLIsNormalised` covers the casings and the rejections. Re-verified: all three casings now emit HSTS. |
| F5 — secrets silently trimmed | **Confirmed and fixed.** `secret()` now reads the raw value, so a password with a significant leading or trailing space survives; a whitespace-only secret still counts as unset. The database key is the one documented exception (`rawKey`): a trailing newline from an env file is a packaging accident, not key material, so it is stripped — but interior characters are preserved so a genuinely malformed key still fails. Test `TestSecretsAreNotTrimmed` covers all three cases. |
| F6 — the chain comment stated the reverse of the code | **Confirmed and fixed.** The actual order is `securityHeaders → requestID → requestLogger → recoverPanic → handler`; the comment claimed logging was inside recovery. The comment now states the real order and why it matters. The `*statusRecorder` downcast in `recoverPanic` is replaced by a one-method `responseState` interface, so the "do not append to a partial response" rule survives a reordering instead of failing silently. |
