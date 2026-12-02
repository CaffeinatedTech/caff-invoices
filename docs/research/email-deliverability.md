# Email deliverability for invoice mail

Normative for F10. Researched 2026-11. The premise: **you send a PDF invoice and no
link.** That premise is the single biggest deliverability risk in this project, and it
is worth understanding why before writing any mail code.

---

## 1. The uncomfortable finding

Invoice mail with a PDF attachment and no body content is the **exact shape** of the
most common invoice-fraud phishing in existence. Filters do not score "is this a
phishing email", they score "does this look like the template criminals use".

So the standard advice — "PDFs are fine from a trusted sender" — is true but
incomplete. Sender reputation buys you a hearing; the message still has to not look
like the scam. That means the mitigations below are not optional polish.

Two things save you here, and both are in scope:

1. Your sending domain (Stalwart) has genuinely good standing and correct
   authentication. That is 80% of the battle and you have already done it.
2. The email **body carries the invoice substance**. See §5.

## 2. Authentication — table stakes, verify not assume

| Item | Requirement | How this project verifies |
|---|---|---|
| SPF | Passes, aligned with the `From` domain (or a subdomain) | Test message to a Gmail account, check `Authentication-Results` header for `spf=pass` |
| DKIM | Signs with a key published in DNS; aligned | Same, look for `dkim=pass` with the right `d=` |
| DMARC | Record exists; `p=quarantine` or better; reports to an address you read | Send to a checker; read the aggregate report |
| Alignment | The **organisational domain** of `From` aligns with SPF or DKIM | The `From` domain must be the aligned one — do not send `From: gmail.com` on behalf of your domain |
| rDNS/PTR | Sending IP resolves to a hostname matching its HELO | Provider panel; Stalwart's docs cover it |
| TLS | Opportunistic at minimum, MTA-STS is a bonus | `openssl s_client` against port 25, and the sent message should show `version=TLS` |

**DMARC alignment is the one that catches people.** `From: you@yourdomain.com` with
DKIM signing `mail.yourdomain.com` is aligned (subdomain of the same org domain).
`From: you@gmail.com` with SPF passing for Stalwart is *not* aligned and Gmail will
treat it accordingly.

**Do not skip this because Stalwart says it handles it.** Stalwart can publish records,
but whether they are *aligned with the domain you actually put in `From`* is a decision
you make in the app config. Write a one-page verification record in
`docs/runbooks/email-verification.md` with the actual `Authentication-Results` you
observed, dated.

### Sending domain vs. apex

If the business apex domain also sends normal human mail, send invoices from a
**subdomain** (`invoices.yourdomain.com`) or at minimum a dedicated From address. This
isolates the invoice stream's reputation: a complaint about one invoice stream cannot
damage personal mail, and DMARC enforcement can be tested on the subdomain first.
Given a single-user business with low volume, the subdomain is cheap insurance.

## 3. Bulk-sender rules: do they apply to you?

The Gmail/Yahoo/Microsoft *bulk sender* thresholds are ~5,000 messages/day. You will
never hit that. **But**: the baseline requirements are not bulk-gated, and Microsoft in
particular rejects unauthenticated mail outright (permanent `550 5.7.15`, no retry, no
spam folder — it vanishes). So:

- Treat authentication as mandatory regardless of volume.
- `List-Unsubscribe` / RFC 8058 one-click is required for *commercial/promotional*
  bulk mail. Invoice mail is **transactional and exempt**. Do not add an unsubscribe
  link to an invoice — it makes no sense and clutters a legal document.
- **However, honour opt-out requests absolutely.** A customer saying "stop emailing me
  invoices" is a *suppression*, not an unsubscribe flow. Implement F10.10 and make it
  override everything.
- Keep the complaint rate near zero. At your volume one complaint is a measurable
  percentage; the 0.1% healthy threshold is ~1 in 1000 messages.

## 4. The attachment

| Rule | Reason |
|---|---|
| **One** PDF, never a zip, never multiple files | Zips are heavily filtered; multiple attachments pattern-match mass mailing |
| **Never password-protected** | Requires a second email, guarantees a support ticket, and encrypted archives are a known malware delivery trick |
| **Descriptive filename**: `2026-0001-Acme-Pty-Ltd-INV.pdf` | `invoice.pdf` is the single most-abused filename in phishing. A specific name is legible to humans and harmless to filters |
| Keep it **well under 5 MB** (aim < 1 MB) | Base64 inflates by ~37%; recipient-side limits are lower than sender-side limits, and an over-limit message fails *after* you think it sent |
| Valid, non-corrupt PDF | A truncated PDF can fail the whole message |
| No JavaScript, no embedded launch actions, no external font fetches | Those are the things scanners actually object to inside a PDF |
| Deterministic content (F9.2) | So a re-send produces the same hash, and so a diff means something changed |

### On the "no link" decision

Links are not inherently bad; *unknown-domain links* are bad, and a link to a login
portal on a domain the customer has never seen is a classic phishing signal. A PDF
attachment from an authenticated, aligned domain with a real body is a defensible
choice — and it satisfies customers who keep invoices offline for their accountant.

The one thing a link would buy you is **open visibility**, and you have deliberately
rejected tracking (F10.9). So the attachment-only decision costs nothing you wanted.

## 5. The body: this is the deliverability feature

A message whose body says only *"Please find your invoice attached"* is:

- textually identical to the phishing template,
- content-free for filters (they see a short body plus a binary blob),
- and unhelpful to the customer if their mail client cannot preview the PDF.

**Therefore F10.5 requires the body to carry the invoice substance:**

```
Subject: Invoice 2026-0001 from Acme Welding — $1,210.00 due 14 Dec 2026
From:    Acme Welding <invoices@invoices.acmewelding.com.au>
Reply-To: accounts@acmewelding.com.au

Hi Sam,

Invoice 2026-0001 for $1,210.00 (incl. GST) is attached and due on
14 December 2026.

  Invoice   2026-0001
  PO        PO-88421          (only when the customer gave one, F4.1b)
  Issued    30 November 2026
  Due       14 December 2026
  Amount    $1,210.00 incl. GST
  Reference 2026-0001   (please use this as your payment reference)

  Payment   PayID 0400 000 000
            BSB 000-000  Account 000000  Acme Welding Pty Ltd

The PDF is attached. If it does not open, reply and I will resend it.

Thanks,
Adam
Acme Welding Pty Ltd — ABN 12 345 678 901
```

Rules derived from this:

- Subject names the invoice **and the amount and due date**. Not "Invoice attached",
  not "URGENT", no all-caps words. Exclamation marks: zero.
- Plain-text part is the real content; the HTML part mirrors it. Never HTML-only.
- **Repeat the amount and due date inside the body.** It is the single largest
  authenticity signal available to the receiving filter and the human.
- Include the payment reference and payment details (the user said they may add these).
  PayID first, then the bank transfer details: it is the faster method and the owner's
  primary instruction. This is what a legitimate invoice does, and its absence is what
  redirection fraud exploits.
- The GST caption is stated only when GST was collected (`incl. GST`). While the business
  is not registered, the body says nothing about GST — the attached PDF carries the
  `$0.00 — GST not collected` note (F5a.2), and repeating it beside the amount reads as a
  disclaimer on the figure rather than a fact about it.
- A real signature with a real human name and a real reply address.
- One sentence offering to resend — it reads as a human, and it is true.
- No images, no buttons, no "Click here to view your invoice".
- No tracking pixel, no invisible preheader trickery.
- Body well under Gmail's 102 KB clipping threshold. Trivially satisfied here.

### Re-send and reminder variants

Different subject, same discipline:

- Re-send: `Invoice 2026-0001 (resent) — $1,210.00 due 14 Dec 2026`
- Reminder: `Reminder: Invoice 2026-0001 — $1,210.00 was due 14 Dec 2026`

Do **not** re-use the identical subject and body for a reminder. Identical repeats look
like a retry loop to a filter, and like a phishing blast to a human. And do not put
"FINAL NOTICE" or "OVERDUE" in caps — those words measurably raise filter scores, and
they do not make anyone pay faster.

## 6. What actually breaks, ranked by likelihood in this setup

1. **Sending an unauthenticated message because a config field was blank.** The app
   should refuse to send when SPF/DKIM preconditions are unverified rather than send
   something that will be binned. At minimum, log loudly at startup and surface a
   banner.
2. **Customer's corporate filter quarantines PDF attachments from an unfamiliar
   sender.** Mitigation is relationship and volume, not code: the first invoice to a
   new corporate customer has the highest risk. Consider a plain-text-only first
   contact, or send from the domain the customer already knows.
3. **Typo'd or dead recipient address causing repeated soft bounces**, which damage
   reputation. Mitigation: validate as much as possible, dedupe customers by email,
   and stop retrying a hard bounce (F10.8).
4. **Volume spike** (e.g. a recurring batch of 40 invoices at once). Not a real risk at
   this scale, but stagger sends by a second or two rather than firing a burst.
5. **Content accidentally looking like spam.** All-caps subject, image-only body, zip
   attachment, `invoice.pdf`, "Click here", a link shortener. All prohibited by F10.

## 7. Verifying it actually works

You cannot verify deliverability by watching SMTP hand off the message. Build the
checks in:

- **Test inboxes:** before go-live, send a real invoice to a Gmail address, an Outlook/
  Hotmail address, and a corporate M365 tenant you control. Inspect the full headers
  for `spf=pass`, `dkim=pass`, `dmarc=pass`, and confirm inbox (not spam).
- **Store the raw headers** of the first successful send of each variant in
  `docs/runbooks/email-verification.md` as evidence, dated.
- **DSN handling:** the envelope sender must be monitored. Parse bounces into
  `email_bounces` so F10.8 has data. A bounce you never read is a reputation leak.
- **Record every send** with Message-ID, recipient, variant, and outcome, so a customer
  dispute is answerable from the app.
- **Watch for the silent-failure shape:** SMTP `250 OK` means the receiving server
  accepted it. It does not mean delivered, and it does not mean inbox. Only inbox
  placement tells you the truth, and only at test time.

## 8. Concrete implementation constraints for Go

- Use `github.com/wneessen/go-mail` (already proven in two local projects) rather than
  hand-rolling MIME. Set `Message-ID` yourself and record it; do not let it be
  generated and discarded.
- `multipart/alternative` with plain text **and** HTML. Building both and setting one
  twice is a real bug class — it silently drops the alternative part.
- Attach with an explicit `Content-Type: application/pdf` and an RFC 2231-encoded
  filename if it contains non-ASCII.
- Envelope sender (`MAIL FROM`) distinct from `From:` is allowed and useful for bounce
  routing, but both must be on your authenticated domain for alignment.
- Do **not** add `X-Mailer` with version strings, `Precedence: bulk`, or
  `Auto-Submitted` except where accurate. `Auto-Submitted: auto-generated` is correct
  for reminders and prevents OOO auto-replies creating loops — use it on reminders,
  not on the initial invoice.
- Timeout every SMTP operation. A hung send must not wedge the queue.

## 9. Sources

- Gmail email sender guidelines + FAQ (support.google.com/a/answer/14229414) — DMARC
  alignment, bulk thresholds, one-click unsubscribe.
- Microsoft "Strengthening Email Ecosystem: Outlook's New Requirements for High-Volume
  Senders" (techcommunity) and the 550 5.7.15 rejection change.
- RFC 8058 (one-click unsubscribe), RFC 5321/5322 (SMTP/message format).
- Stalwart docs: SPF/DKIM/DMARC automatic publication, DKIM rotation.
- Industry guidance on invoice-email deliverability (mailtester.com, check.live-direct-
  marketing.online, dev.to "Your invoice isn't late, it's in a quarantine folder") —
  used for the attachment-filename and body-content findings, corroborated across
  sources rather than taken from one.
- Australian Spam Act 2003 / ACMA guidance and Sprintlaw summary — invoices are
  transactional, hence exempt from unsubscribe requirements but not from honest
  identification.
