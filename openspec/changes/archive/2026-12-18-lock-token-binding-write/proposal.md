Issue: #5029.

## Why

**Persona: developer.** A developer runs OpenTofu with one personal access token. A second token of the same person, for example the token of a CI job, runs at the same time. The developer expects that the lock of the first run stops each state write of the second run, as the unlock already does.

Today the lock of a workspace that the TFE-compatible API takes stores the access token or the job that took it. An unlock from another token or job of the same subject gets 409 and a denied `unit:write` audit entry. A state write does not: the state version create of token B under the lock of token A pays the full state-write guard, but the server accepts it. So the second run can write state while the first run holds the lock.

The user path this change makes work:

1. **CLI.** Token A runs `tofu apply`, which takes the lock. Token B of the same person runs `tofu apply -lock=false` (or a CI job sends a state version).
2. **API.** `POST /api/v2/workspaces/{id}/state-versions` from token B answers 409 with the code `workspace.locked` and the detail `Workspace <id> is locked by User <subject>`.
3. **CLI.** OpenTofu shows `Error saving state: error uploading state: conflict Workspace ws-... is locked by User ...`.
4. **API.** `GET /api/audit/entries?organization={namespace}` holds a denied `unit:write` entry with the reason `the lock was taken with another token or job`.
5. **Docs.** `docs/guides/state-write-gates.md` says which token writes under a lock, and how to write from the other token.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A state version from token B under the lock of token A | 409 `workspace.locked`, "is locked by User" and the holder | Let the run of token A end, or `tofu force-unlock` with `unit:write-forced` |
| A restore from token B under the lock of token A | 409 `workspace.locked` | The same |
| An HTTP backend `POST` that names the ID of a lock of token A | 423 with the lock info | The same |

## Decisions

- **Owner decision (2026-12-18), recorded on issue #5029:** "A TFE state write from token B under a lock that stores token A (or a job) answers 409 with a denied `unit:write` audit entry, even for the same subject. A lock with no stored token keeps the subject rule of ADR 44." The decision extends ADR 44: its decision 9 is silent on two tokens of one subject. This change records it.

## What Changes

- The TFE state version create refuses a write under a lock that stores a token or a job, when the caller is not that token or that job. The answer is 409 `workspace.locked` with the detail that go-tfe reads, before the gates run. The handler writes a denied `unit:write` entry.
- The TFE restore of a state version follows the same rule, because it writes a forced version under the lock.
- A streamed write of the HTTP backend follows the same rule for a lock that stores a token or a job (a lock that the TFE API took on the same unit). The answer is 423 with the lock info, the shape that OpenTofu reads for a locked state.
- The workspace service checks the binding again on each of these paths (declare, streamed write, restore). A caller that names no token fails closed.
- A lock with no stored token and no job (a session, the bootstrap token, the HTTP backend) keeps the subject rule.
- `docs/guides/state-write-gates.md` describes the rule and the way out.

## What main lacks

- The declare compares the subject only: `declareOverrides` calls `w.heldBy(holder)` (`pkg/workspace/workspace.go:388` on main), which compares `w.Lock.Holder` with the subject. `holdsLock` (`internal/api/tfe/state_write.go:317` on main) reads the binding only to decide whether the gates are skipped.
- `TestStoredTokensOfOneSubjectShareNoLock` (`internal/servertest/stored_token_lock_test.go:37` on main) expects 201 on the declare of token B under the lock of token A.
- The restore takes the lock of the same subject with no binding check: `takeRestoreLock` (`pkg/workspace/service.go:2193` on main) returns the workspace when `w.Lock.Holder == holder`.
- The streamed write of the HTTP backend checks the lock ID and the subject only (`holdsNamedLock`, `checkStreamLock`).

## ADR check

The "Changed by" chains and the "Current rule" are from `docs/adr/INDEX.md`.

**ADR 44: A force-unlock fences the old holder, and overrides are opt-in.** Not owner-tagged.

- Changed by: ADR 239 extends decisions 4 and 6; ADR 335 extends decision 5. Current rule: this ADR, with ADR 239, 335.
- Quote (decision 5): "A write without the lock stays refused. Today a declare on an unlocked workspace answers 409 (`workspace.heldBy`). That stays the default."
- Quote (decision 9): "Out of scope. The server makes no attempt to tell two clients with one token apart while one of them holds the lock."
- Effect: Decision 9 is about two clients of one token. It is silent on two tokens of one subject. The owner decision of 2026-12-18 extends ADR 44 for that case. A lock with no stored token keeps the subject rule of ADR 44. Two clients of one token still look like one holder.
- Conflict: none.

**ADR 49: The OpenTofu HTTP backend.** Not owner-tagged.

- Changed by: ADR 239 extends decision 6. Current rule: this ADR, with ADR 239.
- Quote (decision 6): "The lock fence of ADR 44 applies. A POST with `?ID=` must name the" current lock.
- Effect: A lock that the HTTP backend takes stores no token, so its rule does not change. A lock that the TFE API took can store one, and its lock ID is visible in the lock info, so the binding check applies to a streamed write that names it.
- Conflict: none.

**ADR 250: Defense in depth for security code.** Not owner-tagged.

- Quote: "Never use only one layer. Never use either/or. Each layer must stop the attack alone."
- Effect: The handlers and the workspace service each check the binding. Each layer has its own hostile table and a mutation check.
- Conflict: none.

**ADR 382: A repeatable domain refusal goes through the shared denial limiter.**

- Effect: The denied entries go through the recorder and its limiter. A second refusal of one subject and action in one window is counted, not written again.
- Conflict: none.

## Open questions

Open questions: none. The questions that were considered:

- Does the refusal come before or after the gates? Before. The owner decision names 409, and a 403 of a gate would hide the lock. Answered by the owner decision.
- Does a lock with no stored token change? No. The owner decision keeps the subject rule of ADR 44 for it.
- Does the restore count as a state write? Yes. It writes a forced version under the lock, and the issue asks for each TFE write path that honors the lock.
- Does the HTTP backend change? Only for a lock that stores a token or a job. Its own locks store none.
- Does the unlock of the HTTP backend change? No. It is not a state write, and the owner decision is about state writes. Its own locks store no token. An `UNLOCK` of the HTTP backend that names the ID of a lock that the TFE API took for another token of the same subject still releases that lock by the subject rule. The pull request reports this as a separate finding for its own issue.
- Does a force-unlock change? No. It releases the lock whoever holds it, and the next lock stores its own token.
- No schema change: the lock already stores the token and the job.
