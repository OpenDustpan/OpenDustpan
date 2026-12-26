## Context

A canceling job has two ends: the executor finishes the phase, or the server ends it without the executor. Only the second path read the step records.

## Decisions

1. **One question on the job.** `Job.ChangeBegan` in `pkg/job/phase.go` reads the phases up to the current one. It returns true for a deliver phase, a step that changes resources, a step that the job does not have, a phase other than a plan phase with no record, and a job with no current phase.
2. **The claimer selects the event.** `DurableClaimer.Finish` uses the event `release` for a failed phase of a canceling job when `ChangeBegan` is false. For a last phase that succeeds, it uses `phase-done` when `ChangeBegan` is false. The table of transitions does not change, so each other caller keeps its rule.
3. **The same records decide without a finish.** When the executor of a canceling job gives back its claim or loses it, a recorded change, a direct push that began and a step that the job does not have end the job `failed`. The commit of a review request is only on the branch of the job, and the server starts its cleanup, so it does not count. The open of the review request counts, because a person can merge it at once. A running job keeps its rule: the next claim looks for the commit.
4. **The reason.** `Service.Cancel` writes the reason to the job when the job goes to `canceling`. `job.SetsReason` is the one rule for when a change writes the reason, and the store and the memory store both use it.

## Security

| Layer | Rule | Hostile test |
| --- | --- | --- |
| domain | Only the records of the server decide. Unknown or missing records count as a change. | An unknown step, no record, a phase out of range. |
| claimer | The store checks the live claim and the fence before the end. | A failed phase after a change began, with a message that says "canceled". |
| reason | The subject and the reason have a length limit and no control character. | A subject with a line break, a reason above the limit. |
