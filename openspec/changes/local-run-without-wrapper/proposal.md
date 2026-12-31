Roadmap: `docs/roadmap.md:675` (A local run without the wrapper).

## Why

**Persona: developer.** A developer applies from a laptop with plain tofu apply. The run has no associated claim, so the server must serialize it with a whole-unit lock, hold a runner job that starts meanwhile until the lock ends, and show the holder so the team sees why work waited.

The user path this change must make work:

1. **CLI.** Run plain tofu apply against a workspace from a laptop with an access token.
2. **API.** Server grants the whole-unit lock at the lock call and holds a runner job that starts meanwhile in the queue.
3. **Console.** Read the workspace and unit history to see the plain holder, the interval, the end cause, and the wait reason.
4. **Docs page.** Follow the guide for plain run lock behavior and the wrapper alternative.
5. **E2e.** Replay a plain apply during a running runner apply against real OpenTofu with a fake provider log.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Runner job starts while a plain run holds the lock | The job waits without a runner. An authorized reader sees the holder and lock start time. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |
| A plain lock wins the race after dispatch | The server refuses the claim. The job ends as `blocked`. Start a new job after release. | `POST /api/dustpan/v1/namespaces/{namespace}/jobs` |
| Second plain run tries to lock the same workspace | Server refuses with the TFE lock-held error naming the holder identity and lock ID and the wrapper as the claim path, and changes nothing. Wait with lock-timeout or retry after release. | `tofu apply -lock-timeout=10m` |
| Plain run tries to lock while a runner claim is active | Server refuses with the claim-conflict error identifying only the conflict details the caller may see and changes nothing. | `tofu plan -lock-timeout=10m` |

Evidence for the claims above:

- Exit test requires a plain tofu apply to take the whole-unit lock with a waiting runner job and holder in history. Proof: Roadmap step: A person runs plain `tofu apply` on the same workspace. Pass: it takes the whole-unit lock, and a runner job that starts meanwhile waits for it. The history shows the lock holder.
- Repository has claim gate e2e coverage. Proof: e2e/claim_gate_test.go
- Repository has runner protocol code. Proof: internal/api/runnerapi
- Repository has lock holder e2e coverage. Proof: e2e/fence_test.go
- Repository documents manual locks. Proof: docs/guides/manual-locks.md

## What Changes

- Plain TFE-compatible lock with no associated claim takes the whole-unit lock with reason local-without-wrapper.
- When the server knows of a plain holder, it queues the job in FIFO order before dispatch. It allocates no runner. A caller with permission can cancel with `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/cancel`.
- On release, fenced expiry or force-unlock, recheck current permissions, gates and plan freshness before dispatch. Continue the same job only if eligible.
- If a plain lock wins after dispatch, claim registration returns 422 `claim-locked` and stores no claim. The job ends as `blocked` without retry or automatic successor. Other locks keep their existing behavior.
- Workspace row, wait record, history, and audit name the plain lock holder with interval, end cause, and reason.

Out of scope:

- Disjoint claim registration for wrapped local runs
- Merge of concurrent uploads one resource instance at a time
- Port of runner-only features to the local wrapper
- Pulumi CLI claim model

Depends on:

- two-disjoint-claims
- runner-job-overlapping-claim-refused
- strict-case-takes-turns

## Usability

Where the path still costs the person time or surprises them:

- Developer may be surprised that a plain laptop apply makes a team runner job wait; the job status must name the holder and the wait.
- Developer must learn the wrapper path from the lock message when repeated plain runs block others.

## What main already does

Baseline 35a91a8474b3, for M8 item 6 and #4120.

- internal/api/tfe/routes.go:267 registers workspace actions. POST /api/v2/workspaces/{id}/actions/lock and unlock require unit:write. Force-unlock requires unit:write-forced.
- internal/api/tfe/locks.go:77 acquisitionReason sets the local reason for a stored access token outside a job. Other callers can supply the same text.
- pkg/workspace/service.go:885 LockForJobInCollection uses the collection check and workspace revision. pkg/workspace/workspace.go:372 lock mints the ID.
- internal/api/tfe/workspaces.go:818 renders the live lock. The 409 preserves the holder detail and can include a visible acquisition ID.
- docs/guides/long-held-locks.md describes notification without removal. Expiry still needs implementation.

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 26: OpenTofu state** (not owner-tagged).

- Decisions that apply: 3 (changed), 6 (extended).
- Changed by: ADR 31 changes; ADR 44 changes decision 3; ADR 44 extends decision 6; ADR 45 changes decisions 4 and 5; ADR 220 changes decision 2, ADR 281 changes decision 2 and ADR 368 changes decision 3. Chain to the end: ADR 31, ADR 44, ADR 45, ADR 220, ADR 35, ADR 221, ADR 281, ADR 239, ADR 335, ADR 62, ADR 273, ADR 286, ADR 363, ADR 272, ADR 340, ADR 364, ADR 368, ADR 376.
- Current rule: this ADR, with ADR 31, 44, 45, 220, 281, 368.
- Quote: "A new state version needs the lock of the caller."
- Quote: "The server mints a lock ID for each acquisition."
- Effect: Plain run keeps the caller lock check, the server-minted lock ID, and the holder check on unlock and upload.
- Conflict: none.

**ADR 44: A force-unlock fences the old holder, and overrides are opt-in** (not owner-tagged).

- Decisions that apply: 2 (current).
- Changed by: ADR 239 extends decisions 4 and 6; ADR 335 extends decision 5. Chain to the end: ADR 239, ADR 335.
- Current rule: this ADR, with ADR 239, 335.
- Quote: "Every later upload of the stale job carries the old lineage, so the server refuses it with the lineage error of ADR 26 (422)."
- Effect: Check the current binding first. A stale lineage cannot pass the fence.
- Conflict: none.

**ADR 239: A force-unlock needs `unit:write-forced` on every OpenTofu route** (not owner-tagged).

- Decisions that apply: 4 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "A client-encrypted state also needs the switch, as on `main`."
- Effect: The forced-write switch applies only to a lock release on a client-encrypted state; every force-unlock needs unit:write-forced and audit.
- Conflict: none.

**ADR 302: Milestone 8: concurrent applies on one state** (owner-tagged (all decisions)).

- Decisions that apply: 2 (current), 4 (current).
- Changed by: ADR 368 and ADR 369 extend decision 6. Chain to the end: ADR 368, ADR 369.
- Current rule: this ADR, with ADR 368, 369.
- Quote: "Work that the server cannot prove disjoint takes turns."
- Quote: "The `dustpan` CLI wraps the real `tofu` or `pulumi` CLI on the machine of the user, in the same way as the runner wrapper does."
- Quote: “A runner job turns the refusal into the status "blocked".”
- Effect: A runner job can wait before dispatch because it has requested no claim. A refused claim against a plain holder ends the job. Plain OpenTofu keeps its own `-lock-timeout`.
- Conflict: none.

## Open questions

none

Owner decision of 2026-12-31 and implementation choices

- Who waits? Per M8 item 6 and #4120 this change owns durable FIFO admission before a runner takes a claim. This change also owns the race against a plain holder. Only strict claim conflicts use the automatic successor of strict-case-takes-turns. See tasks 2 and 3.
- What identifies the local path? Use the authenticated stored access token on the TFE lock route as a proxy for the documented laptop path. See design.md for limits. ADR 368 decision 7 keeps whole-unit cases and ADR 369 decision 1 preserves the actor.
- What ends a wait? Release, expiry or force-unlock must each trigger a new admission check. Notification alone cannot release a lock. Task 3 requires a safe expiry policy before enabling expiry.
