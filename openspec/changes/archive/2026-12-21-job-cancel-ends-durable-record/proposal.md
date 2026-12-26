---
version: 4
---

## Why

**Persona: developer.** A developer cancels a job that runs on a runner pool. The job must show as canceling while its executor stops, and then as canceled. The background task that backs it must end the same way, so that no record stays open after the cancel.

The user path this change must make work:

1. **API.** The developer sends a cancel request for a job in a namespace.
2. **API.** The developer reads the job with GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job} and sees the state canceling for a running job, and later its end state. A job with no live claim reads canceled at once.
3. **E2e.** A step cancels a job that a runner holds, gives back the claim with the runner key, and checks that the job and its durable operation both read canceled.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The job already ended. | The server answers 409 job.wrong-state. | GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job} |
| The change of the job is in git for good. | The server answers 409 job.wrong-state. | GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job} |

Evidence for the claims above:

- The pack lists a durable recorder type in the job package. Proof: pkg/job/recorder.go:73 (type DurableRecorder)
- The pack lists the function that builds the recorder in the server wiring. Proof: pkg/dustpan/runners.go:571 (func newDurableRecorder)
- The pack lists a PostgreSQL function that starts a durable operation inside a state write. Proof: internal/store/postgres/state_close.go:106 (func startDurableOperation)

## What Changes

- No product code changes. The change writes the spec of the behavior on main, corrects the cancel requirement of `job-actions`, and adds tests and the guide page.
- The cancel of a dispatched job with no live claim ends the job and its durable operation as canceled in one transaction.
- A job in queued or awaiting-approval has no open durable operation for its current phase, so its cancel ends the job only. The operation of an earlier phase stays as it ended.
- The cancel of a job in awaiting-state ends the job and starts the operation that abandons the delivery. After a direct push or a merged review request the server refuses the cancel.
- The cancel of a running job moves the job to canceling (state machine of pkg/job/state.go: Running with EventCancel gives Canceling) and records the request on the durable operation. The executor then ends both in one transaction. The operation ends canceled. The job ends by what happened: canceled, failed, succeeded or awaiting-state.
- A claim that expires during the cancel is ended by the next claim, with the same rule as a give-back.
- No new route is added. The existing job cancel route keeps its path.

Out of scope:

- Job start rules and the other follow-ups of the first review round.
- Cancel of a Pulumi update.
- The work of the operation that abandons a delivery.

Depends on:

- job-start-follow-ups-1321
- `job-start-follow-ups-1321` (the part before it in the split)

## Usability

Where the path still costs the person time or surprises them:

- A 409 does not say in its code whether the job ended or its change is in git. The developer reads the job to see it. The guide page says so.

## What main already does

Main does all of this behavior. `Jobs.Apply`, `Claimer.Release`, `Claimer.Finish` and `Claimer.Claim` write the job and its durable operation in one transaction on both stores. The change adds the tests, the e2e step and the guide page.

Each fact names its file, line and function on main.

- The DurableRecorder type exists in the job package. (`pkg/job/recorder.go:73 (type DurableRecorder)`)
- The server wiring builds the recorder. (`pkg/dustpan/runners.go:571 (func newDurableRecorder)`)
- The PostgreSQL store starts a durable operation in a state close. (`internal/store/postgres/state_close.go:106 (func startDurableOperation)`)
- The PostgreSQL store exposes durable operations. (`internal/store/postgres/durable.go:45 (func Store.DurableOperations)`)
- The refusal of a cancel is one function. (`pkg/job/phase.go:178 (func CheckCancel)`)
- The claim that ends a canceling job with a lost claim is in the claimer. (`pkg/job/claimer.go:947 (func DurableClaimer.endUnrunnable)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

No ADR is touched.

## Open questions

none

Questions considered and answered:

- Does the change touch a numbered decision? The pack names no ADR for this item, so no ADR is quoted. The drafter found no conflict in the pack.
- Is the change security code? No. It changes no product code. It adds no authorization rule, so the existing authorization actions of the cancel route stay.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
