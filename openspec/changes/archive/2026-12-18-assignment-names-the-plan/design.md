## Design

`appliesPlan(j, kind, phase)` in `internal/api/runnerapi/assignment_plan.go`
is true only for an apply phase whose phase right before it is a plan phase.
The claimer and the dispatch of an apply phase use the same phase, so
`planToApply` no longer walks back to an older plan phase. Then
`assignmentPlan(j, phase)` copies the ID and the kind, size and SHA-256 of each
part into `protocol.Plan`. The fields `Secret`, `ItemKey`, `StoredSize` and
`StoredMD5` do not go to the launcher.

The plan comes from the job that the claim of the session names. The request
carries no plan ID, so a launcher cannot name the plan of another job.

Each layer stops a hostile plan alone:

- `checkPlanBinding`: the job is the job of the claim, its unit is in the
  namespace of the pool and of the fence, and the phase names the operation of
  the session. Else `runner.ErrClaimLost`.
- `checkStoredPlan`: the stored row is checked with an allowlist (exists, not
  redacted, ID, part kinds, no kind twice, sizes, hashes, the part
  `plan-apply`). Else `job.ErrPlanStale`. A row from another version or a
  changed database row does not reach the launcher.
- `recordPlanRefusal`: each refusal writes one denied `runner.session.refused`
  entry with a reason code and no text of the plan.

The read of a part (`GET /session/plan/parts/{part}`) runs the same binding and
plan checks, because its headers hold the stored size and hash.
