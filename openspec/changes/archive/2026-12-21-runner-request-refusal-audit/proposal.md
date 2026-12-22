Issue: #4400.

## Why

**Persona: operator.** An operator reads the installation audit log to find out who tries to use a runner route without a valid credential. The session routes write an entry for each refusal. The other runner routes do not: a request with a refused release header, a bad proof of a runner key, or a guessed join token leaves no record. The operator sees nothing.

Evidence on main 6726d8f: `checkRelease` and the proof checks of `checkRunner` in `internal/api/runnerapi/enforce.go` return their error with no call of the recorder, and `join` in `internal/api/runnerapi/protocol.go` records only a body that does not decode. The new tests fail on main.

## What Changes

- The release check and the proof check of the runner-key routes write one denied entry `runner.request.refused` with a fixed reason.
- The release check of the join route and of the workspace claim routes writes the same entry.
- A join that is refused after its body decoded writes one denied entry `runner.join.refused` with a fixed reason.
- `docs/reference/runner-api.md` lists the reasons.

Fix boundary: the answers of the routes do not change. The session routes, the session exchange, the step-end route and the refusal of a job token keep their own entries.

## User path

The operator opens the audit log of the installation and filters by the action `runner.request.refused` or `runner.join.refused`. The reason code says which check refused. The reference page maps each code to its cause. No command changes.

## ADR check

- ADR 250 (decided by the project owner), defense in depth: "Fail closed and record: an unknown value, a parse error, missing configuration or a dependency error means deny. Every denial and every use of a privilege goes to the audit log." The change does what this step asks. No conflict. Changed by ADR 382 and ADR 396. The current rule is ADR 250 with both.
- ADR 382: a repeatable refusal goes through the shared denial limiter. The change uses that limiter. No conflict. ADR 396 decides about usage errors of the CLI, which do not reach the server. No conflict.
- `CLAUDE.md` adds (owner, 2026-11-23): "The server audits each call that reaches it." No conflict.

No other ADR speaks about these entries: `rg -l 'runner.request.refused|runner.join.refused' docs/adr docs/rfc` gives no file.

## Open questions

none

- Which routes? All routes that share `checkProtocol` and do not have an entry: join, rotate, heartbeat, poll, the claim routes of a runner key and the workspace claim routes of a job token.
- Which identity does an entry name? The runner ID only after its proof verified. Before that, the caller chose the ID, so the entry names no runner.
- Can a flood fill the log? No. The denial limiter keys the entries by client and reason before the proof, and by runner and reason after it.
- Does a retired runner that keeps polling fill the log? No. The limiter writes one entry for each window and counts the rest.
