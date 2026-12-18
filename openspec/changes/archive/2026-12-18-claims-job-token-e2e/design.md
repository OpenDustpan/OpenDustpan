## Context

The job token path of the claim route needs the job ID, and binds the token to its job and its workspace. The job store ends each accepted claim of a job in the transaction that moves the job to a terminal state.

## Decisions

1. **Real runner jobs.** The step uses the fake runner and the fake launcher of the suite (`jobTokenOfAJob`, `secondJobToken`), so each job token comes from the credentials route of a launcher session.
2. **The end of a job.** The step ends each job with a finish of its one phase through the launcher session. A plan job has one phase, so the job moves to a terminal state.
3. **The check.** The claim list shows each claim with its state, and an end time only for an ended claim.

## Risks

- None for the product. The step adds about 3 seconds for each store.
