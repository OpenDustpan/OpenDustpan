Issue: #5127.

## Why

**Persona: administrator.** An administrator reads the audit log to see who calls the runner claims routes. A job token that the server refused (unknown, ended, expired or taken over) left no entry.

## What Changes

- A job token that the claims routes refuse writes one denied entry with the action `runner.claim.token-refused`, the client address and a fixed reason: `job-token-ended` or `job-token-invalid`.
- The answer stays 401.
- The user guide `docs/guides/claims.md` names the entry.

## Decisions

- The entry goes to the installation scope only. The token service gives no unit or namespace for a refused token, and a forged or taken-over token has no row. (Change to the comment of the issue, which says the namespace when the row is found: reading it needs a new typed error in `pkg/jobtoken`, which is a follow-up.)
- The shared denial limiter bounds the entries: one entry for each client network and reason in a window, so a flood of forged tokens cannot fill the audit log.

## Usability

The administrator finds the refusal in the audit log with the reason and the client address, and no token text.

## ADR check

No ADR or RFC speaks about this behavior. Conflict: none.

## Open questions

none
