# 469. The limit of 1 hour of a SAML assertion includes the clock skew of 2 minutes

Status: accepted · 2026-12-22. A decision of the lead (PM). ADR 321 marks the decision that this ADR changes "(PM)" too

Changes:

- Changes ADR 321 decision 15: a `NotOnOrAfter` can be 1 hour and the clock skew after the receipt. A record refuses a second use until the skew after the `NotOnOrAfter`.

## Context

ADR 321 decision 15 refuses an assertion whose `NotOnOrAfter` is more than 1 hour
after the receipt. Some identity providers can issue assertions of exactly 1 hour.
When the clock of such a provider is ahead of the clock of the server by some
seconds, the `NotOnOrAfter` is more than 1 hour after the receipt. The server then
refuses each sign-in.

ADR 321 decision 14 accepts a clock that differs by at most 2 minutes. So the
server still accepts an assertion for 2 minutes after its `NotOnOrAfter`. Decision
15 stores the ID only until the `NotOnOrAfter`.

## Decision

1. **The limit (PM).** The server refuses an assertion with no `NotOnOrAfter`, or
   with a `NotOnOrAfter` more than 1 hour and the clock skew of 2 minutes after
   the receipt.
2. **The record (PM).** The record of a used assertion refuses a second use until
   the `NotOnOrAfter` and the clock skew. A record must outlive the last time at
   which the server accepts the assertion. If it ends earlier, a copy of the
   assertion signs in again in the time between.

## Consequences

- No record refuses a use for longer than 1 hour and two times the skew after the
  receipt, so 1 hour and 4 minutes. The row can stay in the table for some time
  after that, until the server deletes it.
- A stolen assertion that nobody used can work for at most 2 minutes longer than
  with the limit of ADR 321.
