# Bounce fixtures

Synthetic delivery-status notifications, shaped like what real servers emit. There is no
real address, host or Message-ID here: `example.com`/`example.net` are the reserved test
domains and the 192.0.2.10 address is from the TEST-NET-1 documentation block.

| File | What it proves |
|---|---|
| `bounce-hard-postfix.eml` | A `multipart/report` with `Status: 5.1.1` and `Action: failed` is classified **hard**, the recipient is read from `Final-Recipient`, the diagnostic is the server's own text, and our Message-ID is recovered from the `text/rfc822-headers` part. This is the shape Stalwart and Postfix emit. |
| `bounce-soft-exchange.eml` | A `4.4.1` with `Action: delayed` is **soft**, so it retries rather than blocking the address. |
| `bounce-plain-text.eml` | A non-MIME bounce with no delivery-status part still classifies from `Status: 5.1.2`, and `X-Failed-Recipients` names the recipient. |
| `not-a-bounce.eml` | A customer reply in the same mailbox is not a bounce: `ParseDSN` returns `ErrNotABounce` rather than recording it. This is the fixture that keeps a mailbox full of replies from looking like a wall of failures. |
