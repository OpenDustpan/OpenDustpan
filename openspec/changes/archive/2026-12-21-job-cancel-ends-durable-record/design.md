## Context

The pack shows DurableRecorder (pkg/job/recorder.go:73) and newDurableRecorder (pkg/dustpan/runners.go:571). This change checks that no path of a cancel ends the job and its durable record in two separate writes. A failure between two writes would leave one open.

## Decisions

1. **One transaction.** Each end of a job as canceled writes the job state and the durable record in the same transaction. This is the same rule that the state write follows with startDurableOperation (internal/store/postgres/state_close.go:106).

2. **Running jobs go to canceling.** A cancel of a running job follows the state machine (pkg/job/state.go: Running with EventCancel gives Canceling) and the durable store contract (a cancel of a running operation only records the request). The executor, or the next claim after a lost claim, ends both records later, in one transaction.

## Structure

No new store method. `Jobs.Apply` writes the cancel of a job. `Claimer.Release` and `Claimer.Finish` write the end by the executor, and `Claimer.Claim` writes the end after a lost claim. Each writes the job and its durable operation in one transaction.

## Risks

- A store adapter that does not support the joint write fails the conformance suite.

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Consistency of the cancel | 0 jobs that end canceled with an open durable record | jobs | each cancel on SQLite and PostgreSQL |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Cancel transaction | The database write fails. | The client sends the cancel again. | The job and the durable record are unchanged. |
