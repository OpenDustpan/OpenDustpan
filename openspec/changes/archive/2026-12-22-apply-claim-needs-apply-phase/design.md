# Design

## The rule

`Job.HasApplyPhase` reads the stored phases of the job. The operations `apply`,
`destroy` and `refresh` have an apply phase. The operation `plan` and a drift check
have none.

## Two layers

| Layer | What it does | Test |
| --- | --- | --- |
| The handler of the claims route | Reads the job of the token and refuses it before the registry | `TestClaimNeedsAnApplyPhase`, with a registry that lets each job pass |
| The claim registry | Calls `ClaimRegistryConfig.CheckApplyJob` before the store transaction, for each claim that names a job | `TestRegistryRefusesAClaimOfAJobThatDoesNotApply` |
| The function behind it | Refuses a job that is missing, ended, on another unit or without an apply phase | `TestApplyJobs` |
| The complete server | A plan job gets 403, a job that applies gets its claim | `TestJobTokenClaimsEndWithTheirJobs` (e2e) |

A registry with no reader of jobs refuses each claim of a job token. A store that does
not answer refuses the claim too, with 500 and no denied entry, because it is a
fault and no denial.

## What stays

A job that applies can still register a claim in its plan phase, before a person
approves. The plan is the source of the resources, so the claim comes from there. The
claim is only on the workspace of the job, and it ends with the job.
