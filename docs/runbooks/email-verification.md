# Runbook — email deliverability verification

This is the evidence trail for `docs/requirements.md` F10. **Do not tick M7 without
filling this in with observed output.** "Stalwart is in good standing" is a belief
until it is written down here with a date.

## Status (2026-11-28, end of M7)

| Section | State |
|---|---|
| §1 DNS records | **PENDING OWNER** — no domain, DNS control or sending host in the build environment |
| §2 inbox placement (Gmail/Outlook/M365) | **PENDING OWNER** — this is M7's real proof and it is NOT claimed |
| §2 local delivery drill | **DONE** — see §2a: real STARTTLS delivery, received message parsed, attached PDF byte-identical to the stored document |
| §3 regression checks | **DONE offline** — each is a named test in `internal/mail` (see the table in §3) |
| §4 bounce path | **PARTIAL** — DSN parsing and the poller are proven against committed fixtures with a fake mailbox; the live "send to a dead address and read the real DSN" step is **PENDING OWNER** |
| §5 known risks | recorded below |
| §6 break-glass | written, unexercised |

The distinction matters: the offline suite proves the message shape and every decision the
code makes. It cannot prove reputation, authentication or inbox placement, and this
document must not be read as claiming them.

## 1. DNS records — verified, not assumed

Record what is actually published (`dig`), not what the panel says should be.

```
dig +short TXT invoices.example.com          # SPF
dig +short TXT default._domainkey.invoices.example.com   # DKIM public key
dig +short TXT _dmarc.invoices.example.com   # DMARC policy
dig +short -x <sending-ip>                   # PTR / rDNS
```

| Check | Expected | Observed (date) |
|---|---|---|
| SPF includes the Stalwart sending host, ends in `-all` or `~all` | | |
| DKIM selector published, `v=DKIM1; k=rsa; p=...` | | |
| DMARC `p=quarantine` or `p=reject`, `rua=` to an address that is read | | |
| DMARC alignment: `From:` domain is the aligned domain | | |
| PTR resolves to the HELO name | | |
| Stalwart DKIM key rotation scheduled | | |

**Alignment is the one that fails silently.** `From: invoices@invoices.example.com`
signed by `invoices.example.com` is aligned. `From: acmewelding@gmail.com` is not,
regardless of SPF passing for the Stalwart host.

## 2a. Local delivery drill — what WAS proven (2026-11-28)

A real SMTP conversation, not the fake transport:

```
sink: a local SMTP server on 127.0.0.1:2587 with STARTTLS and a self-signed certificate
app:  caff-invoices worker --once, CAFF_SMTP_HOST=127.0.0.1 CAFF_SMTP_PORT=2587
      SSL_CERT_FILE=<the sink's cert>   (only so the drill's own certificate verifies)
```

Observed dialogue (from the sink's log):

```
S: 220 sink.local ESMTP
C: EHLO localhost:8098
S: 250-sink.local / 250-STARTTLS / 250-AUTH PLAIN LOGIN / 250 OK
C: STARTTLS
S: 220 2.0.0 Ready to start TLS
TLS: TLSv1.3 TLS_AES_256_GCM_SHA384
C: AUTH PLAIN <redacted>
S: 235 2.7.0 Authentication successful
C: MAIL FROM:<invoices@invoices.example.com>
C: RCPT TO:<sam@example.com>
C: DATA
RECEIVED-BYTES: 43045
S: 250 2.0.0 Ok: queued as ABC123
```

The received message, parsed back with a second MIME implementation:

```
Date               Sat, 28 Nov 2026 13:21:18 +0000
Message-ID         <2f6290f37d0148633d0ea392bd6404a9.INV-2026-0001@localhost>
From               Acme Welding <invoices@invoices.example.com>
To                 sam@example.com
Reply-To           <invoices@example.com>       (see the note below)
Subject            Invoice INV-2026-0001 from Acme Welding — $1,210.00 due 14 December 2026
MIME-Version       1.0
Auto-Submitted     (absent — correct for an initial send)
Precedence         (absent)
X-Mailer           (absent — WithNoDefaultUserAgent)
User-Agent         (absent)
List-Unsubscribe   (absent — transactional, not bulk)
parts: multipart/mixed > multipart/alternative > [text/plain 586 B, text/html 1965 B]
       + application/pdf  name=2026-0001-Acme-Pty-Ltd-INV.pdf  bytes=28382
```

**The attachment was the stored document, byte for byte:**

```
received sha256 = 18f85a65cc08534773c0726cf352c8d46a92a32152d16812e4a5dd4391811e90
stored   sha256 = 18f85a65cc08534773c0726cf352c8d46a92a32152d16812e4a5dd4391811e90
```

That is F9.1 carried into the inbox: the bytes a customer opens are the bytes in the
encrypted database, not a render.

**Two defects the drill found and fixed** (both are in `PROGRESS.md`):

1. The `Message-ID` was `…@localhost` because the drill's `CAFF_SMTP_FROM` was set but the
   `Message-ID` domain is derived from it — and the sink saw `From: …@invoices.example.com`
   with `Message-ID …@localhost` because the row was queued while the From was still
   unconfigured. A configured deployment cannot hit this, but it is recorded because a
   `Message-ID` on the wrong domain is a DMARC-alignment oddity.
2. A row that failed twice and then succeeded showed the acceptance **and** the old 550 side
   by side. Fixed: an accepted row never displays a stale earlier error.

## 2. Inbox placement test — the actual proof

Send a real invoice (real PDF, real body) to each test destination. Then inspect the
**received headers** and record the result verbatim.

| Destination | Landed | `spf=` | `dkim=` | `dmarc=` | Notes |
|---|---|---|---|---|---|
| Gmail personal | | | | | |
| Outlook.com / Hotmail | | | | | |
| M365 corporate tenant | | | | | highest-risk case |
| Yahoo | | | | | |

Paste the `Authentication-Results` header for each (redact the addresses):

```
Authentication-Results: mx.google.com;
   dkim=pass header.i=@invoices.example.com header.s=default;
   spf=pass (google.com: domain of ... designates ...);
   dmarc=pass (p=QUARANTINE sp=QUARANTINE dis=NONE) header.from=invoices.example.com
```

Also record, for the same message:

- **Attachment filename as received**: `2026-0001-Acme-Pty-Ltd-INV.pdf` (not
  `invoice.pdf`).
- **Body rendered with images disabled**: must be fully legible. There are no images,
  so it must be unchanged.
- **Plain-text part**: readable in a text-only client (`mutt` or a `--text` view).
- **Size**: total message size, and confirmation it is under the 1 MB target and far
  under any 5 MB ceiling.
- **Gmail "show original"**: no `message clipped`, no `List-Unsubscribe` (correct for
  transactional), `Message-ID` present and ours.

## 3. Regression checks to repeat after any mail change

Each is a named test, so "repeat after a mail change" is `go test ./internal/mail/`:

- [x] `Message-ID` present, owned by us, and recorded in `email_log` —
      `TestCapturedMessageCarriesEveryHeaderF10Names`, `TestMessageIDIsUniqueAndNamesTheInvoice`,
      and the store's `TestClaimEmailTakesEachRowOnce`
- [x] `Date` and `MIME-Version` present — `TestCapturedMessageCarriesEveryHeaderF10Names`,
      `TestDateHeaderIsTheInjectedOne` (the injected time, not the wall clock)
- [x] `multipart/alternative` with a real `text/plain` **and** `text/html` part —
      `TestBothAlternativePartsArePresent` (also asserts the part order)
- [x] exactly one `application/pdf` part, explicit content type —
      `TestCapturedMessageCarriesEveryHeaderF10Names` (`Content-Type: application/pdf`,
      `Content-Disposition: attachment`)
- [x] no `<img>` tag, no tracking pixel, no link, no `Click here` —
      `TestBodyIsNotThePhishingTemplate` (both parts, plus `Precedence`, `X-Mailer`,
      `User-Agent` and `Auto-Submitted` absent on the initial send)
- [x] subject contains the invoice number, the amount and the due date, and no urgency
      words, capitals or exclamation marks — `TestSubjectNamesTheInvoiceAmountAndDueDate`
- [x] body repeats amount, due date, reference, BSB, account number, account name and PayID —
      `TestBodyCarriesTheInvoiceSubstance`
- [x] reminder carries `Auto-Submitted: auto-generated`; the initial invoice does not —
      `TestReminderIsAutoSubmittedAndTheOthersAreNot`
- [x] reminder has a *different* subject *and* a body that is true after a partial payment —
      `TestEachVariantHasItsOwnSubject`, `TestReminderTellsTheTruthAboutAPartialPayment`
- [x] the attachment is not truncated and is byte-identical to the stored bytes —
      `TestAttachmentIsNotTruncated` (all 256 byte values), and the live drill above
- [x] an over-size message fails loudly — `TestOversizeMessageFailsLoudly`
- [x] header injection via a name or address is refused or collapsed —
      `TestHeaderInjectionIsRefused`

## 4. Bounce path — verified by actually bouncing one

You cannot trust bounce handling that has never seen a bounce.

### What is proven offline (2026-11-28)

The fixtures in `internal/mail/fixtures/` are three real server shapes plus a negative
control, described in that directory's `README.md`. Proven by test:

1. [x] A `multipart/report` with `Status: 5.1.1` and `Action: failed` classifies **hard**,
       the recipient comes from `Final-Recipient`, the diagnostic is the server's own text,
       and our `Message-ID` is recovered from the `text/rfc822-headers` part —
       `TestHardBounceIsClassifiedHardAndNamesTheMessage`.
2. [x] The DSN is written to `email_bounces` and matched to the queue row by `Message-ID`,
       which is then failed and never retried —
       `TestPollRecordsAHardBounceAndMarksTheAddress`.
3. [x] The next send is refused with the bounce's diagnostic and needs the explicit
       override — `TestAHardBounceOnRecordIsOverridableNotSilent`,
       `TestAHardBounceWarnsAndNeedsTheOverride`.
4. [x] A `4.4.1`/`Action: delayed` report is **soft**: recorded, not blocked, and the send
       retries — `TestPollRecordsASoftBounceWithoutBlocking`.
5. [x] A customer reply in the same mailbox is not a bounce —
       `TestACustomerReplyIsNotABounce`, `TestPollIgnoresACustomerReply`.
6. [x] Polling repeatedly does not create a second bounce row —
       `TestPollIsIdempotentAcrossRuns`.
7. [x] A hard bounce does **not** silently suppress the address, so a forged DSN cannot stop
       a real customer's invoices — `TestAHardBounceStopsTheRetryButDoesNotSuppressTheCustomer`.

### What needs the owner (PENDING)

1. [ ] Send to a deliberately invalid address at a domain you control
       (`does-not-exist@yourdomain`) and confirm the DSN arrives at the envelope sender
       (`CAFF_SMTP_ENVELOPE_FROM`). This also proves the envelope sender is routed.
2. [ ] Point `CAFF_BOUNCE_IMAP_*` at that mailbox and run `caff-invoices worker --once`;
       confirm the log reports `bounces: fetched=1 hard=1`.
3. [ ] Open the invoice: the panel must show "A previous send to this address hard-bounced"
       with the server's own diagnostic, and the override checkbox.
4. [ ] If a full mailbox can be arranged, confirm the soft path retries rather than marking
       the address. A `4xx` at RCPT TO from the sink in §2a is the cheap version of this.

## 5. Known risks specific to this project

| Risk | Mitigation | Verified? |
|---|---|---|
| Attachment-only body reads as phishing | Body carries full invoice substance (F10.5) | |
| Generic `invoice.pdf` filename | Descriptive filename (F9.3) | |
| Unknown sender to a corporate filter | First-contact risk is inherent; keep volume low, replies monitored | |
| Typo'd customer address causing repeated soft bounces | Validate at the boundary; dedupe customers by email | |
| Batch of recurring invoices firing at once | Stagger sends; the queue should not burst | |
| Unauthenticated send because a config field was blank | Startup preflight refuses to send and warns in the UI | |
| Double send after a crash mid-send | Never retry once acceptance recorded (F10.7) | |

## 6. Break-glass

If a customer reports not receiving invoices:

1. Check `email_log` for the Message-ID and outcome.
2. Check the DSN mailbox for a bounce for that Message-ID.
3. Ask the customer to check quarantine for that sender domain, and to add it to
   safe senders — this is the honest answer for a corporate filter.
4. Verify the current send still authenticates (§2) before blaming the recipient.
5. Consider whether the recipient domain is filtering on *attachment from unknown
   sender*; a plain-text-only re-send with the same content is a legitimate fallback.
