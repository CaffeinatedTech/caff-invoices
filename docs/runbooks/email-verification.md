# Runbook — email deliverability verification

This is the evidence trail for `docs/requirements.md` F10. **Do not tick M7 without
filling this in with observed output.** "Stalwart is in good standing" is a belief
until it is written down here with a date.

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

- [ ] `Message-ID` present, owned by us, and recorded in `email_log`
- [ ] `Date` and `MIME-Version` present
- [ ] `multipart/alternative` with a real `text/plain` **and** `text/html` part
      (a regression here silently degrades to one part)
- [ ] exactly one `application/pdf` part, explicit content type
- [ ] no `<img>` tag, no tracking pixel, no link
- [ ] subject contains the invoice number, the amount and the due date
- [ ] body repeats amount, due date, reference, and payment details
- [ ] reminder carries `Auto-Submitted: auto-generated`; the initial invoice does not
- [ ] reminder has a *different* subject and body from the initial send

## 4. Bounce path — verified by actually bouncing one

You cannot trust bounce handling that has never seen a bounce.

1. Send to a deliberately invalid address at a domain you control
   (`does-not-exist@yourdomain`) and confirm the DSN arrives at the envelope sender.
2. Confirm the DSN is parsed into `email_bounces` with a hard-bounce classification.
3. Confirm the next attempt to send to that customer shows the warning and requires
   an explicit override.
4. Send to a full mailbox (or a greylisted/faked 4xx) if you can arrange it, and
   confirm soft-bounce retry behaviour rather than a permanent mark.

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
