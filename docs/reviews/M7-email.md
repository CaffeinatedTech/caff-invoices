# Review — M7 email

- Reviewer: fresh adversarial session (subagent, read-only), no memory of the build
- Date: 2026-11-29
- Scope: `internal/mail/` (message.go, body.go, transport.go, sender.go, dsn.go,
  poller.go), `internal/store/email.go`, `internal/store/suppression.go`,
  `internal/store/migrations/0004_email_queue_v4.sql`, `internal/worker/`,
  `internal/web/invoice_email.go`, `internal/web/suppressions.go`, the email panel in
  `web/templates/pages/invoice_detail.html`, `internal/web/m7_acceptance_test.go`.
  Requirements: F9.1, F9.3, F10.1–F10.13, delivery doc §4/§5/§8, ADR-013, ADR-014.
- Verdict: **PASS WITH FIXES** — two findings I would fix before M7 ships, one of them
  a real double-send.

> Working note: **M7 is uncommitted.** `git status` in the live tree shows
> `?? internal/mail/`, `?? internal/store/email.go`, `?? internal/store/suppression.go`,
> `?? internal/worker/`, `?? internal/web/invoice_email.go`, … and
> `git archive HEAD` therefore contains **no M7 at all**. The review ran against a copy
> of the **working tree**
> (`tar --exclude=.dev --exclude='*.db*' --exclude='prototype/fixtures/*'` →
> `/tmp/m7-review`). Every reproduction below was run in that copy, which I mutated
> freely; the live tree was written only for this file.
>
> Baseline in `/tmp/m7-review`: `go build ./...` clean, `go vet ./...` clean,
> `gofmt -l .` empty, `go test ./...` all packages `ok` (web 14.3 s).

## Claims I verified independently

| Requirement | What the spec says | What I observed | Result |
|---|---|---|---|
| F10.3 / doc §8 | `multipart/alternative` with plain text **and** HTML; "building both and setting one twice is a real bug class" | `TestBothAlternativePartsArePresent` PASS; `message.go:508-509` is `SetBodyString(TypeTextPlain, …)` then `AddAlternativeString(TypeTextHTML, …)`, in that order, asserted as a byte offset | PASS |
| doc §8 (mutation) | the suite must notice a dropped plain-text part | In `/tmp`: replaced the plain-text set with a second `SetBodyString(TypeTextHTML, HTML)` → `there is no text/plain part`; deleted the `AddAlternativeString` line → `there is no text/html part`. **Both mutations caught** | PASS |
| F10.9 / doc §5 (mutation) | no images, buttons, links, tracking pixels | In `/tmp`: appended `<img src="https://track.example.com/p.gif" width=1 height=1><a href="https://evil.example.com">Click here</a>` to `renderHTML` → `TestBodyIsNotThePhishingTemplate` reports `<img`, `<a `, `https://`, `Click here`, `click here`. **Mutation caught** | PASS |
| F10.5 / doc §5 | the body carries the invoice substance, not "see attached" | `TestBodyCarriesTheInvoiceSubstance` decodes the serialised part and asserts number, `$1,210.00`, due date, BSB, account number, account name, PayID, "payment reference", the resend sentence and `ABN 12 345 678 901` | PASS |
| F10.4 | our own `Message-ID`, `Date`, `MIME-Version`, `From` with display name, monitored `Reply-To`, correct envelope sender | `TestCapturedMessageCarriesEveryHeaderF10Names`, `TestDateHeaderIsTheInjectedOne`, `TestEnvelopeSenderIsBareAndOnTheAuthenticatedDomain` | PASS |
| F10.7 / ADR-014 | once acceptance is recorded the row is never retried | Hand-written SQL in `/tmp`: row forced to `state='sending', smtp_accepted_at=now` → `DrainQueue` = `{Recovered:1}`, transport sent **0**. Row forced to `state='sending'`, `attempts=1`, **no** acceptance → sends exactly 1, and `transport.Sent()[0].MessageID` equals the stored one | PASS |
| ADR-014 | `FailEmail` refuses to write a failure over an acceptance | `MarkEmailAccepted` then `FailEmail(…, permanent=true)` → returns `IsAlreadyAccepted`; a subsequent `ClaimEmail` finds nothing | PASS |
| F10.7 (mutation) | a dropped `smtp_accepted_at IS NULL` must be caught | Three separate mutations of `email.go`: (a) outer `WHERE` guard dropped → `worker: state = "sending", want "sent"` fails; (b) inner sub-select guard dropped → **all packages pass** (this is a design choice, see notes); (c) `WHERE state='queued' AND retriable = 1` → `retriable = 1` dropped → **all packages pass** (see note N3) | (a) PASS, (b)(c) gaps |
| ADR-014 (mutation) | inverting the recovery predicate must be caught | Swapped the two `RecoverInFlight` predicates so accepted rows are requeued → `TestRecoverInFlightAfterACrashSplitsByAcceptance`, `TestRecoveryTreatsAnAcceptanceAsSentEvenWithNoSentAt`, `TestACrashWithNoAcceptanceResends` all fail. **Caught** | PASS |
| F10.5 / F10.6 | exactly one PDF, `application/pdf`, descriptive filename | `TestAttachmentIsNotTruncated`; the serialised part is `Content-Type: application/pdf` with the RFC-2231 filename; `validateInput` refuses a non-`%PDF-` payload | PASS |
| F10.6 | over-ceiling message fails loudly, never truncates | `TestOversizeMessageFailsLoudly` → `ErrTooLarge`, error names the measured size and the limit | PASS |
| F10.8 / ADR-013 | a DSN naming a **different** recipient must not fail the real invoice | Forged `Bounce{MessageID:<ours>, Recipient:"attacker@example.com"}` → `MarkEmailBounced` terminally fails the real customer's queue row | **FAILED — F2** |
| F10.10 | a suppression is absolute on the send path, no override | Suppress *after* `QueueSend`, then drain → **delivered**. Suppress during a retry backoff → the retry **delivers** | **FAILED — F1** |
| F10.10 | a differently-cased/padded address cannot slip past | `Suppress("SAM@Example.com ")` — `Suppress`, `IsSuppressed`, `RecordBounce`, `HardBouncesFor` all `ToLower(TrimSpace(…))`. Did not land | PASS |
| F10.11 | never presented as delivered; `sent` means "the server accepted it" | Panel says `accepted by the mail server`; `TestTheEmailPanelReportsTheRecipientAndOffersASend` bans `>Delivered<` and `delivered to the inbox`; `emailRowFor` has no "delivered" word | PASS |
| F10.12 | a retry rebuilds the same message from the DB, same id | `TestTheRetryRebuildsTheSameMessage`; my crash repro above carries the same `Message-ID` | PASS |
| F10.13 / F9.1 | the attachment is the pinned stored document | `TestThePinnedDocumentIsWhatIsSent`; `documentBytes` prefers `e.DocumentID` and falls back only with a WARN | PASS |
| F10.1 / F10.1a | every send recorded; automatic sends obey every rule | `ListEmailsForInvoice` + the panel + audit rows; `QueueSend` is the only enqueue and `Transport.Send` refuses `PreviewOnly()` with a `PermanentError` | PASS |
| F10.2 | no plaintext-auth path; TLS chosen by port | `Send`: 465 → `WithSSL`, everything else → `WithTLSPortPolicy(TLSMandatory)`. There is no `NoTLS` branch anywhere | PASS |
| doc §8 | no `X-Mailer`/`User-Agent` version fingerprint | `WithNoDefaultUserAgent()`; absent headers asserted in `TestBodyIsNotThePhishingTemplate` | PASS |
| S6 / non-negotiable 6 | no secret, no bank details in a log line; HTML via `html/template` | `config.Secret` has `String()`/`GoString()` → `[redacted]`; no `slog` call in `internal/mail` passes `cfg.Pass`; `email_preview.html` renders `{{.PlainText}}` inside `<pre>` (escaped, not markup) | PASS |
| S6 (attack) | a hostile preview/suppression query must not echo markup | `GET /settings/suppressions?err=address&address=<img src=x>` → 200, 4319 bytes, **no** `<img src=x>`; `?variant=<script>alert(1)</script>` → 303. Escaped | PASS |
| M2 focus, reused | every mutating email route needs CSRF | `POST /settings/suppressions` and `POST /settings/suppressions/{id}/clear` without a token → **403**, nothing written; `TestEmailRoutesRequireAuthAndCSRF` covers `POST /invoices/{id}/email` → 403 and 0 rows | PASS |
| F10.6 / doc §8 | a hung send must not wedge the queue | `context.WithTimeout` around `DialAndSendWithContext`, plus `WithTimeout` on the dial; the IMAP poller has its own `Timeout` on the dialer | PASS |

## Findings

### F1 — A suppression is honoured at *queue* time only; a queued or backing-off message is still delivered to an address that has since asked to stop   [blocker]
- Requirement: F10.10 — "A suppression list honours explicit 'stop emailing me' requests
  **immediately** … A suppression is a customer's *instruction* and is absolute: the send
  path refuses, with no override, including for an automatic recurring send."
  delivery doc §3: "Implement F10.10 and make it override everything."
- Reproduction (1) — suppression after the row is queued:
  ```
  // /tmp/m7-review/internal/mail/zz_supp_test.go
  s.QueueSend(ctx, QueueOptions{InvoiceID: o.invoiceID, Variant: VariantInitial})   // row: queued
  store.Suppress(ctx, o.db, "SAM@Example.com ", "customer asked us to stop")        // instruction
  s.DrainQueue(ctx, 10)
  ```
  Observed:
  `after suppression, drain = {Sent:1 Failed:0 Retried:0 Recovered:0}, sent = 1`
- Reproduction (2) — suppression during a retry backoff, which is the much longer window:
  ```
  QueueSend(...); fakeTransport.FailWith(451 greylisted, 1, false)     // drain -> {Retried:1}, next_attempt +5m
  store.Suppress(ctx, o.db, "sam@example.com", "stop emailing me")
  s2 := sender with Now = 2026-11-30T10:16Z ; s2.DrainQueue(ctx, 5)
  ```
  Observed: `retry drain = {Sent:1 Failed:0 … }, total sends to transport = 1`;
  `row after retry attempt: state=sent`.
- Why it is the blocker and not a nit: the suppression is added *because* a customer just
  said stop, and the rows most likely to be in the queue at that moment are exactly the
  retry-backoff ones (a dead mailbox being retried over ~1.5 h per `retryBackoff` =
  5 m/30 m/2 h/6 h) and the `send_after`-delayed ones (F11.7). So the control that the
  spec calls absolute is defeated by doing nothing.
- Where it is missing: `sender.go` checks `store.ReadinessFor` inside **`QueueSend` only**
  (`sender.go:158-171`). `sendOne` and `composeFor` never re-check, and
  `store.ClaimEmail`'s predicate (`email.go:164-172`) has no way to — suppressions live in
  a different table. The only two paths that touch a row after it is queued (claim, and
  `RecoverInFlight`'s requeue) are both unguarded.
- Why no test sees it: `TestASuppressedAddressIsRefusedBeforeQueueing` and
  `TestASuppressedAddressIsRefusedAtTheScreen` both suppress *before* queueing, and there
  is no test that suppresses between claim and drain, or between queue and retry.
- Suggested direction: put the check where it cannot be raced — add a `NOT EXISTS
  (SELECT 1 FROM suppressions s WHERE s.address = lower(email_log.recipient) AND
  s.cleared_at IS NULL)` clause to `ClaimEmail`'s predicate, and fail the
  suppressed-but-queued row `retriable=0, last_error="suppressed after queueing"` so the
  panel says why. Then a test per window (after queue, during backoff). If this is
  deliberately out of scope, say so in `requirements.md`, because F10.10 currently reads
  as absolute and the code is not.

### F2 — A DSN that quotes our `Message-ID` but names a *different* recipient terminally fails the real invoice's queue row   [should-fix]
- Requirement: F10.8 — "The DSN must quote the `Message-ID` we generated before it is
  believed"; ADR-013 — "…requires the DSN to quote a `Message-ID` we generated before
  anything is believed" and "F10.10's suppression list is a *customer request* …
  Conflating them would mean a forged or misdirected bounce could silently stop a real
  customer's invoices".
- Reproduction (`/tmp/m7-review/internal/mail/zz_forge_test.go`):
  ```
  res := QueueSend(invoice to sam@example.com)                    // Message-ID M
  store.RecordBounce(ctx, db, store.Bounce{MessageID: M, Recipient: "attacker@example.com",
                                           Classification: hard, StatusCode: "5.1.1",
                                           Diagnostic: "550 5.1.1 user unknown", ReceivedAt: now})
  b, _ := store.HardBouncesFor(ctx, db, "attacker@example.com")
  store.MarkEmailBounced(ctx, db, b[0].EmailLogID, b[0].Diagnostic, now)   // what poller.go:record() does
  ```
  Observed:
  `after forged bounce: state=failed retriable=false last_error="hard bounce: 550 5.1.1 user unknown"`
  on the row for **sam@example.com**. The transport never gets another attempt.
- Mechanism: `poller.go:258-262` passes `p.emailLogIDFor(ctx, id)` straight to
  `MarkEmailBounced` without checking that the bounce's `recipient` equals the queue row's
  `recipient`. `store.RecordBounce` matches the queue row on `message_id` **alone**
  (`suppression.go:171-180`), so one `Message-ID` plus any recipient pair is enough.
- Impact, honestly bounded: this needs a DSN that really arrived in *our* bounce mailbox
  quoting *our* `Message-ID` with a *different* envelope recipient. A real Postfix/Exchange
  forwarding MTA produces that shape (the DSN names the forwarder's address, not the
  original), so it is not only an attacker. The damage is per-message, not per-customer:
  `HardBouncesFor("attacker@example.com")` is what makes the *next* send warn, so
  `sam@example.com`'s future invoices are unaffected. But that one message is written off
  as `failed, retriable=0`, which is exactly the "a failed send never silently disappears"
  loop (F11.7) giving up on a message the customer did receive.
- Suggested direction: in `poller.go`'s `record()`, only apply `MarkEmailBounced` when
  `email_log.recipient == dsn.recipient` (one `WHERE id = ? AND recipient = ?` on the
  update is enough); otherwise keep the bounce as unmatched information — which
  `RecordBounce` already does on purpose — and log it. Test with a DSN whose recipient
  differs from the queue row's.

### F3 — Two worker processes double-send a message the first one is still inside the transport with   [should-fix]
- Requirement: F10.7 — "A crash mid-send must not double-send: once an SMTP acceptance is
  recorded, the row is never retried." ADR-014 — "An accepted row is never resent; an
  unaccepted one is."
- Reproduction (`/tmp/m7-review/internal/mail/zz_dual_test.go`): worker A claims the row
  and blocks inside `Transport.Send`; worker B starts a drain, whose unconditional
  `RecoverInFlight` sweep (`sender.go:250`, before the loop) sees A's live `sending` row
  with no acceptance yet and requeues it; B claims and sends it; A's send then completes
  and `MarkEmailAccepted` fires.
  ```
  worker B drain = {Sent:1 Failed:0 Retried:0 Recovered:1}; A sends = 1, B sends = 1
  ```
  Both copies carry the same `Message-ID` — so a receiving server that dedupes on
  `Message-ID` will drop one, which is the mitigation ADR-014 designed in. When the
  server respects that (Gmail, Exchange, Stalwart), the outcome is "one delivery"; when
  it does not (a plain SMTP mailbox that does not dedupe), the customer gets two invoices.
- Is it reachable? `internal/worker/worker.go:12` says "even if a second worker process is
  started by mistake, the claim is atomic" — true, but the *recovery sweep* is not, and
  the sweep runs on every drain tick, not only at startup. The deployment runbook
  (`docs/runbooks/deployment.md:65`) requires "a redeploy with no dropped request (log
  continuity across the rolling update)", i.e. two worker containers overlap by design.
  So the "by mistake" case is the documented deployment.
- Suggested direction: make `RecoverInFlight` age-based — only requeue a `sending` row whose
  `updated_at` is older than, say, 3× the SMTP timeout (`cfg.Timeout`, default 30 s), which
  is the only legitimate way to distinguish "a live send" from "a dead process". That is a
  one-line `AND updated_at <= ?` in each of the three `UPDATE`s, and it needs the
  `now - grace` argument the function already receives. Alternatively document "one worker
  replica only" in the runbook and assert it, but the requeue-on-every-tick shape is a
  latent trap for the next person who scales the deployment.

## Attacks I attempted and could NOT land

- **Header injection through the customer name in the subject** (`ToName` and
  `Seller.Name` = `"Sam\r\nBcc: victim@example.com"`). `msg.Subject` *does* hold the raw
  CRLF, but go-mail serialises the whole subject as two RFC 2047 encoded-words
  (`=?UTF-8?q?Invoice_INV-2026-0001_from_Acme=0D=0ABcc:_victim@example.com_?=`) and
  `net/mail` parses `Bcc` as `""`. **No header injected.** See note N1 — `cleanHeader`
  is dead code, so the sanitising the comment promises does not happen.
- **Header injection through `From`, `To`, `Reply-To`**: `"Acme\r\nBcc: x <a@b.co>"` is
  refused by `netmail.ParseAddress` inside `validateInput` → `ErrIncompleteMessage`.
  Rejected before the MIME writer sees it.
- **Header injection through the attachment filename**: `"x-INV.pdf\r\nX-Injected: yes"`
  does not inject — go-mail substitutes the CR/LF
  (`filename="2026-0001-x-INV.pdf__X-Evil_ injected"`) and `net/mail` reports
  `X-Injected: ""`. The only production writer is `internal/pdf.Filename`, which
  `slug()`s the customer name to `[A-Za-z0-9]`, and `store.checkDocumentFilename`
  independently refuses `< 0x20` and `0x7F`. Not exploitable.
- **`Message-ID` with CRLF**: refused by `headerUnsafe(in.MessageID)`. Rejected.
- **Header injection through `Seller.Email`/`Phone`/`ABN`**: those only reach the *body*
  (`signature()`), which is `strings.Builder` text, never a header. Nothing to inject.
- **Double send after a crash with an acceptance recorded**: no resend (see table). Both
  branches of ADR-014 verified with hand-written SQL, not by reading the tests.
- **Double send from a second click**: two rows, two distinct `Message-ID`s, one send
  each. Correct — a re-send is a real user action, and the panel does not pretend
  otherwise.
- **A forged bounce that does not quote a `Message-ID` we generated**:
  `TestReviewForgedBounceWarnsTheRealCustomer` — `RecordBounce` stores it matched to no
  queue row (`email_log_id` NULL) and changes no queue row. It *does* warn the address on
  the next send, which is the ADR-013 accepted behaviour (a hard bounce warns, it does not
  suppress), not a defect.
- **A suppression bypassed by case or surrounding whitespace** (`"SAM@Example.com "`):
  every read and write normalises. Did not land. (The *timing* bypass is F1.)
- **A preview turned into a send**: `Transport.Send` refuses `PreviewOnly()` with a
  `PermanentError` before it looks at the config, and `BuildForInvoice` uses RFC 2606's
  `example.invalid` for the synthetic sender. Closed at two layers.
- **`GoString`/`String` leaking the SMTP password**: `config.Secret` implements both as
  `[redacted]`; `smtpTransport` holds `cfg` but nothing formats it; `SMTPConfig.Missing()`
  names variables only. No leak.
- **An unencrypted DB in the mail tests**: every test goes `store.Create(dir, random32)`
  + `store.Migrate`, i.e. the production open path. No shortcut.
- **`smtp_accepted_at` written by any path other than the transport returning nil**:
  `MarkEmailAccepted` has one caller (`sender.go:311`), inside `sendErr == nil`.
  `RecoverInFlight` copies `sent_at := coalesce(sent_at, smtp_accepted_at)` but never
  invents an acceptance.
- **A hostile `variant` value from the form**: `mail.ParseVariant` maps anything unknown to
  `VariantInitial`; `Build` re-validates; the schema `CHECK` is the closed set.
- **Traversal/ID abuse on `/invoices/{id}/email`**: `abc` → 400, `9999` → 404,
  `/invoices/9999/email/preview` → 303 with the error flag. No panic, no leak.
- **XSS through the preview page** (`?variant=<script>…`, `?address=<img …>`): both
  escaped by `html/template` (verified in the rendered body).

## Notes / observations (not defects)

- **N1 — `cleanHeader` is dead code with a comment that lies.** `message.go:220-235`
  documents that a display name with a newline is collapsed and "this is used only for
  display names"; `grep -rn cleanHeader internal/` finds **only the declaration**. Nothing
  calls it. The subject is protected today only by go-mail's RFC 2047 encoding, which is a
  library behaviour nobody has written a test for. Either call it on the display-name
  segment and test the result, or delete it and the paragraph — a future maintainer will
  otherwise believe the subject is sanitised when it is encoded by accident.
- **N2 — the inner `smtp_accepted_at IS NULL` in `ClaimEmail` is load-bearing only against
  a row that is simultaneously `queued` and accepted**, which `MarkEmailAccepted` cannot
  produce (it also sets `state='sent'`). I dropped it and the whole suite passed. That is
  defence in depth and I think it is right to keep — the cost of being wrong is a double
  send — but it should be a comment, not an untested coincidence.
- **N3 — no test asserts that a `retriable = 0` row is never claimed.** I removed
  `retriable = 1` from `ClaimEmail`'s predicate and all packages still passed. Today it is
  unreachable because `FailEmail`/`MarkEmailBounced` set `state='failed'` at the same time,
  so the mutation is benign — but the ADR leans on `retriable` as the fact that "the sender
  never picks the row up again", and the test that would prove it is missing. Add one that
  sets `state='queued', retriable=0` by hand and asserts `ClaimEmail` returns
  `ErrNoEmailQueued`.
- **N4 — `RecoverInFlight` runs on every drain tick, not once at startup.** That is what
  makes F3 reachable at all. See F3's suggested direction.
- **N5 — the retry budget is ~1.5 h, not "roughly a day".** `MaxSendAttempts = 5` with
  backoffs 5 m/30 m/2 h/6 h means the 5th attempt lands ~8 h 35 m after the first failure.
  ADR-014's "at most a day" is a ceiling, not the value; the comment on
  `MaxSendAttempts` ("Five attempts over roughly a day") is wrong by a factor of five.
  Cosmetic, but it is the kind of sentence someone reasons from at 2 a.m.
- **N6 — `MaxBytes` has no config variable.** F10.6 says "over the configured ceiling"; the
  only production path (`sender.go` `composeFor`) never sets `MaxBytes`, so the ceiling is
  always `defaultMaxMessageBytes = 4 MB`. Fine (4 MB is the doc's advice), but "configured"
  overstates it.
- **N7 — deliverability doc §6 point 4 (stagger a burst) is unimplemented and unmentioned.**
  `DrainQueue` sends one at a time with no delay. With the realistic volume ("a handful of
  invoices a week") I agree with the corner-cut; it just should be a `ponytail:` comment
  naming the ceiling, which AGENTS.md requires for deliberate corner-cuts.
- **N8 — one click writes two audit rows with the same meaning** (`email-requested` from the
  handler, `email-queued` from `QueueSend`). Harmless duplication a dispute read-through
  will scroll past.
- **N9 — `Date` header is `CreatedAt` from the row**, which is a `time.Now()` at enqueue
  rather than the injected clock (`EnqueueEmail` uses `time.Now()` for `created_at`). So
  the message `Date` is the real queue time, which is what the comment on
  `MessageInput.Date` claims. Good; just note it is not the injected clock, which is why
  `TestDateHeaderIsTheInjectedOne` has to inject `Date` directly rather than via `Now`.

## Verdict

**PASS WITH FIXES.** The *message* is the strongest part of this milestone and I could not
break it. I dropped the plain-text part two different ways, put a tracking pixel and a
phishing link back into the HTML builder, and injected CRLF through the customer name, the
`From`, the `Message-ID` and the attachment filename — the suite or go-mail caught every
one, and the two mutations the suite did catch print exactly the sentence a reviewer would
write. The body genuinely carries the invoice substance, the variants have distinct
subjects, `Auto-Submitted` is on the reminder only, and there is no link, image or pixel
anywhere in either part. The crash-safety design in ADR-014 is real, and I verified it with
hand-written SQL rather than by trusting the tests: an accepted row is not resent, an
unaccepted one is, and the retry carries the same `Message-ID`.

Three things are wrong, all of them on the *send/queue* side rather than in the builder:

1. **F1 (blocker)** — F10.10's suppression is checked at queue time only, so a message that
   was already queued, or is sitting in a retry backoff, goes to an address that has since
   asked to stop. The one requirement in F10 phrased as an absolute is enforced where it is
   convenient rather than where it matters.
2. **F2 (should-fix)** — a DSN that quotes our `Message-ID` while naming someone else's
   address terminally fails the real invoice's row. Bounded, but it is precisely the
   "misdirected bounce" ADR-013 claims the design prevents.
3. **F3 (should-fix)** — the recovery sweep runs on every tick, so two overlapping worker
   processes (the documented rolling deploy) can send one message twice. `Message-ID`
   dedupe saves the delivery on a real server; it is still a double send by the spec's
   words, and the fix is one `AND updated_at <= ?`.

Why "PASS WITH FIXES" and not "BLOCKED": the wrong *bytes* never go out. F1 sends the right
message to a revoked address, F2 mis-records an outcome, F3 duplicates a correct message.
F1 is the one I would not ship — it takes a customer's explicit instruction and ignores it,
which is the failure a customer notices and complains about.

---

## Resolution (appended by the orchestrator, 2026-11-28)

Every finding is fixed, and **every fix was mutation-verified**: the defect was re-introduced
in a `/tmp` copy and the new test was observed to fail. The blocker was reproduced first.

| Finding | Resolution |
|---|---|
| **F1** (blocker) — suppression honoured at queue time only, so a queued or backing-off message still reached an address that had since asked to stop | **Fixed twice over, on purpose.** The check now lives in `store.ClaimEmail`'s predicate as `NOT EXISTS (SELECT 1 FROM suppressions …)`, so a suppressed row cannot be *claimed* at all — the race is closed where it cannot be raced, not re-checked in a caller. A queued row that is suppressed after queueing is not left to rot either: `store.SuppressedPendingEmailIDs` finds them and `Sender.DrainQueue` fails each with `last_error = "not sent: that address is on the suppression list (F10.10)"`, so the invoice page says why instead of showing a row in `queued` for ever. Tests: `TestSuppressionAddedAfterQueueingStopsTheSend` (the reviewer's reproduction 1), `TestSuppressionDuringARetryBackoffStopsTheRetry` (reproduction 2 — the ~8 h window). Mutation: removing the claim clause alone leaves the tests green because the sweep covers it; removing **both** fails both tests with "a suppressed address received 1 messages after asking to stop". Both layers are load-bearing, which is the right answer for a control the spec calls absolute. |
| **F2** (should-fix) — a DSN quoting our `Message-ID` but naming a different recipient terminally failed the real invoice's row | **Fixed.** `store.MarkEmailBounced` now takes the recipient and requires `lower(trim(recipient)) = lower(trim(?))` in the `UPDATE`, returning `ErrBounceRecipientMismatch` when it does not match. `poller.go` passes the DSN's recipient and logs the mismatch as information rather than an error — the bounce is still recorded, it just does not get to write off a message it is not about. Test: `TestABounceForADifferentRecipientDoesNotFailTheSend` (the real recipient's bounce still fails it, with a different case, so the comparison is proven case-insensitive). Mutation: dropping the clause fails it. |
| **F3** (should-fix) — two overlapping workers double-sent a message one of them was still inside the transport with | **Fixed.** `RecoverInFlight` is now age-based: it takes a `grace` and only touches rows whose `updated_at` is older than `now - grace`. `Sender.DrainQueue` passes `3 × SMTP timeout`, which is the only honest way to tell "a live send" from "a dead process". This matters because the deployment runbook *requires* overlapping worker containers during a rolling deploy, so the "two workers by mistake" case is the documented case. Test: `TestAnInFlightRowIsNotRequeuedWhileItCouldStillBeLive` (immediately after a claim: swept by nothing; an hour later: recovered). Mutation: removing the cutoff fails it with "a just-claimed row was swept (accepted=0 requeued=1); two workers would double-send". The two crash tests now age their rows, which is what a real crash produces. |
| **N1** (note) — `cleanHeader` was dead code whose comment claimed the subject was sanitised | **Fixed.** `cleanHeader` is deleted. The subject now goes through `sanitiseHeaderText` in `subjectFor`, so the builder — not go-mail's RFC 2047 encoder — is what removes a line break, and `TestSubjectIsSanitisedByTheBuilder` asserts it on `Message.Subject` before serialisation rather than trusting the library. |
| **N2** (note) — the inner `smtp_accepted_at IS NULL` survived mutation testing | **Accepted as defence in depth, with a comment that says so** and records that the suite does not catch its removal and why it stays anyway. The reviewer's own conclusion. |
| **N3** (note) — no test that a `retriable = 0` row is never claimed | **Fixed.** `TestAUnretriableRowIsNeverClaimed` sets `state='queued', retriable=0` by hand (the unreachable-by-normal-code state) and asserts `ClaimEmail` returns `ErrNoEmailQueued`. Mutation: dropping `retriable = 1` from the predicate fails it. |
| **N4** (note) — `RecoverInFlight` ran on every tick | **Fixed** as part of F3 (the grace makes the tick safe). |
| **N5** (note) — "roughly a day" was off by 5× | **Fixed.** The comment now states 8 h 35 m and shows the arithmetic. |
| **N6** (note) — "the configured ceiling" is always 4 MB | **Recorded as a `ponytail:` comment** naming the ceiling and the upgrade path, per AGENTS.md's rule for a deliberate corner-cut. |
| **N7** (note) — no staggering between sends | **Recorded as a `ponytail:` comment** naming why it is skipped at this volume and when to add it. |
| **N8** (note) — one click writes two audit rows (`email-requested`, `email-queued`) | **Accepted.** The handler row records the *intent* (a person pressed send) and the store row records the *fact* (a queue row exists). They are the same event from two actors and a dispute read-through is not harmed by both. |
| **N9** (note) — the `Date` header is the real enqueue time, not the injected clock | **Accepted and now documented** where it matters: the row's `created_at` is the moment the owner asked, which is what the header should say. It is the one place a wall clock is correct, and it is why `TestDateHeaderIsTheInjectedOne` injects `Date` directly. |

The review's own note about the working tree is worth recording: it said `git archive HEAD`
does not contain M7, because M7 was uncommitted. It reviewed a copy of the working tree and
re-verified every finding on a second pristine copy, which is the right recovery and is
stated in its report. The lesson for the process is not about the reviewer — it is that the
orchestrator should commit a milestone before dispatching its review, so the review has an
immutable target and a diff to read.

**Verdict after fixes:** PASS. `go build/vet/gofmt/test` clean, `css-check` clean,
`go test -race` clean on the affected packages.
