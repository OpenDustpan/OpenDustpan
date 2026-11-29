---
version: 1
---

## Why

**Persona: runner operator.** A runner operator runs the launcher on team hosts and needs the server to refuse a bad step report in a plain, recorded way. This change is the server half that the launcher-steps change gave up (`130-138-launcher-steps-execution`). The launcher cuts its output at 64 KiB per chunk. The server must hold the same bound, so that a changed or hostile launcher cannot send more.

The user path this change must make work:

1. **API.** A launcher sends a log chunk to `PUT /runner/v1/session/steps/{step}/logs/{seq}`. A chunk of at most 65536 bytes is stored. A chunk above that is refused with 400 `invalid`, and the refusal has an audit entry.
2. **API.** A launcher reports the exit of a step on `PUT /runner/v1/session/steps/{step}/end` (the route of `stepEnd`). A refused report has an audit entry with the claim, the step and the reason.
3. **Docs page.** Read the chunk bound and the refusal table in docs/reference/runner-api.md.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A log chunk has more than 65536 bytes. | 400 `invalid`, message "a log chunk has at most 65536 bytes". The chunk is not stored. The audit log has one entry with the reason `chunk-too-large`. | Send chunks of at most 65536 bytes, or use the launcher, which cuts its output at that size. |
| A step exit report has another exit code than the first report. | 409 `conflict`. The server keeps the first code. The audit log has one entry for the refusal. | Report the exit once. A repeat with the same code is accepted. |
| An exit report carries a handoff token with no claim. | 409 `claim-lost`. The audit log has one entry. | `opendustpan status` |

Evidence for the claims above:

- The log chunk route and the exit route exist on main. Proof: docs/reference/runner-api.md:169.
- The refusal reason `chunk-too-large` is in the docs table of refusals on main. Proof: docs/reference/runner-api.md:229.

## What Changes

- Add the NEW constant `MaxSessionLogChunk` (65536) to the runner protocol package, pkg/runner/protocol/protocol.go, beside `MaxLogChunksPerStep`. The adapter in internal/api/runnerapi/session.go reads a chunk against this constant. The job model keeps its own bound of 1 MiB in pkg/job/artifact.go, as a second layer.
- Refuse a chunk above 65536 bytes with 400 `invalid` and the refusal reason `chunk-too-large`. The change adds no error code in internal/errcode (see design, decision 1).
- Write one audit entry for each refused exit report in `stepEnd`. The entry names the claim, the job, the step and the reason, through the same refusal recorder as a refused log chunk.
- Keep the refusal of a second exit report with another code (existing behavior). Add its test row and its audit entry.
- Update docs/reference/runner-api.md for the bound and the refusal table.
- Amend ADR 131 for the chunk bound (a wording refinement with a Changelog entry, see the ADR check).

Out of scope:

- The launcher side: the cut at 65536 bytes, the rate of 100 chunks per second and the launcher audit entries stay in `130-138-launcher-steps-execution`.
- The pool limit `runner.limit` and the caps of chunks per step and per phase (`MaxLogChunksPerStep`, `MaxLogChunksPerPhase`). They stay as they are.
- A rate limit on the server for chunks per second. The existing per-step and per-phase caps and the shared denial limiter stay.

Depends on:

- 130-138-runner-protocol-claims

## Usability

- A launcher that follows the docs never meets the refusal, because it cuts at the same size. A person who writes a custom client gets one plain message with the number.
- The refusal of an exit report is visible in the audit log, so a person can explain why a step kept its first code.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The server refuses a log chunk above the job model bound (1 MiB) with 400 `invalid` and the reason `chunk-too-large`. This change lowers the bound of the protocol adapter to 65536 bytes. (`pkg/job/artifact.go:25 (MaxLogChunk)`, `internal/api/runnerapi/session.go:657 (func readLogChunk)`, `internal/api/runnerapi/session.go:703 (logRefusedChunkTooLarge)`)
- The server already writes one audit entry for a refused log chunk, with the action `runner.log.refused`, through the shared denial limiter. The change adds no new entry for the chunk. (`internal/api/runnerapi/session.go:833 (func Handler.recordLogRefusal)`)
- A second end of a step with the same exit code changes nothing. Another exit code returns `job.ErrConflict`, and the adapter answers 409 `conflict`. The first code stays. This is existing behavior: the change adds a test row and the audit entry only. (`pkg/job/record.go:279 (func EndStepRecord)`, `internal/api/runnerapi/errors.go:273 (func writeError mapping of job.ErrConflict)`)
- `stepEnd` answers a refused report through `writeError` and writes no audit entry. (`internal/api/runnerapi/session.go:505 (func Handler.stepEnd)`)
- The log of a step has at most 20,000 chunks and the log of a phase at most 100,000. (`pkg/runner/protocol/protocol.go:157 (MaxLogChunksPerStep)`)
- `runner.limit` is the code of the pool limit, so it does not fit a chunk. (`internal/errcode/catalog_runner.go:13 (RunnerLimit)`)
- No tag shipped, so no released launcher sends a chunk above 65536 bytes. (`git tag` of the repository lists nothing at the time of writing)
- The docs page gives 1 MiB for a chunk. (`docs/reference/runner-api.md:169`, `docs/reference/runner-api.md:229`)

## ADR check

Each quote is copied from the file in `docs/adr/`.

**ADR 131: The runner protocol** (not owner-tagged).

- Decisions that apply: 12 (current), 14 (current).
- Changed by: ADR 139 extends decision 6. Chain to the end: ADR 139, ADR 282, ADR 304, ADR 343, ADR 310.
- Current rule: this ADR, with ADR 139.
- Quote: "Limits. A JSON body has at most 4 MiB. A log chunk has at most 1 MiB, a part of a plan at most 256 MiB, and a sweep report at most the limit of ADR 164."
- Effect: The ADR sets an upper bound of 1 MiB. A bound of 64 KiB is inside it, so no decision is broken. The sentence about the chunk is refined to 64 KiB with a Changelog entry and a Changed-by item, as the ADR rules allow for a wording refinement. No tag shipped, so no shipped client needs the old bound.
- Conflict: none.

**ADR 164: Cloud sweeps on the team's runner, with the runner's read-only identity** (not owner-tagged).

- Decisions that apply: none for this change. The change touches the job session routes, not the sweep session routes.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Which error code does an oversize chunk use? The code `invalid` of the protocol error shape (400), because ADR 131 decision 12 lists `invalid` for a bad field and the docs table of refusals already lists `chunk-too-large` as a reason under `invalid`. The code `runner.limit` means the pool limit (409). A new catalog code would add a second meaning for one wire code and no client reads it.
- Does a shipped launcher send chunks above 65536 bytes? No. `git tag` lists no tag, so no launcher shipped. The cap is therefore safe to lower. The launcher of the change `130-138-launcher-steps-execution` cuts at 65536 bytes, and the two caps match.
- Does the audit entry for an oversize chunk need new work? No. `recordLogRefusal` writes it on main. The change covers only the exit report.
- Does the first exit code stay for a repeated report? Yes, on main. The change keeps it and adds the audit entry.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
