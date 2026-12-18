Issue: #4831.

## Why

**Persona: operator.** An operator runs a server that anyone can reach. The session exchange kept one nonce row for each request, also for a made-up handoff token, because the proof proves possession of the new key and not of the token. A caller with no real token could grow the table without limit.

## What Changes

- The exchange checks the handoff token with a read-only store call before it keeps the nonce. Only a token that may open a session keeps a row.
- New store method `CheckHandoffToken` on the memory fake, SQLite and PostgreSQL stores, with a conformance case.
- A replay of one proof after the token is used answers `token-used`, not `bad-proof`. A launcher token sent to the proxy session still answers `bad-proof`.
- The round-trip budget of the sweep flow goes from 143 to 150.

## Decisions

- The check comes before the nonce (question 1 of the issue), because it closes the gap at its source. A limit for each client or a cap on the table would leave the rows in place.
- The refusal writes the same unverified handoff entry that `OpenSession` writes.
- The handler and the conformance suite each define the one-method interface that they assert: `SessionStore` may not grow past 8 methods, and a new exported type must be reachable from the SDK surface.

## Usability

The runner sees the same answers as before, except that a replay of a used token answers `token-used`. The reference page names the order of the checks.

## ADR check

No ADR or RFC speaks about this behavior. Conflict: none.

## Open questions

none
