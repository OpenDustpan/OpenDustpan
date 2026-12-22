## Context

The job token names a job. The store of the job tokens refuses it when the job ended or lost its claim. A cancel moves the job to `canceling`, and the claim stays live, so the tool can stop.

## Decisions

1. **One rule for each request with a job token.** `identity.CancelingJobRule` is in the chain of authorizers. It refuses each action of a canceling job that is not on its short list. A new route or a new action is refused without a change of the rule.
2. **A mark on the route.** The action `unit:write` is also the action of a new lock. So a route marks the last write and the unlock with `identity.WithLastWrite`. A route without the mark is refused.
3. **The lock names its job token.** The workspace service compares the job token of the lock with the job of the request. This rule is for every job.
4. **A second question after the body.** A write asks about the job before the body and again before the commit.
5. **The lease asks about the job.** The one function that reads the update of a lease request asks the port of the job. An update that a person started has no job, and no question.
6. **The encryption needs a running step.** The step records of the server tell that a step of the apply phase runs. A step of an earlier claim does not count.
7. **The grace is one constant**, `runner.SessionCancelBound`, for the token, the claim and the lease.

## Contract

`identity.JobCancels`, the port of the rule. Each method returns an error that wraps `identity.ErrJobNotFound` for an unknown job:

- `Canceling(ctx context.Context, jobID string) (bool, error)`
- `ApplyStepRuns(ctx context.Context, jobID string) (bool, error)`

The job ports of the state services. Each method returns nil, or an error that wraps `identity.ErrDenied` for a job that may not do it. Any other error means that the answer is not known:

- workspace: `CheckLock(ctx context.Context, jobID string, id workspace.ID) error`
- stack: `CheckLease(ctx context.Context, jobID string, id stack.ID) error`
- stack: `CheckEncrypt(ctx context.Context, jobID string, id stack.ID) error`

No route, no request body and no success answer changes. A refusal answers 403 with the code `access.denied`, or 403 with `gate.denied` for a state write of a plan phase. After the end of the token the answer is 401.

## Security

| Layer | Rule | Hostile test |
| --- | --- | --- |
| store of the job tokens | No token for a job that does not run. No match after the end or the grace. | An issue for a canceling job, a request one second after the grace. |
| token rule | A short list of actions, and the mark of the route. | Each action on a marked and on an unmarked route, a store that fails. |
| service | The job, its unit by stable ID, its phase and its own lock, before the body and before the commit. | The lock of the same person, the lock of another job, an end during the body. |
| handler | A refusal writes a denied audit entry. | Each route after the cancel and after the end. |

A failure to read the job never gives a right, and it is not a denial.
