## Design

`assignmentPlan(j, kind, phase)` in `internal/api/runnerapi/session.go` returns
nil for a kind that is not `apply`. Else it calls `planToApply(j, phase)`, the
function that `getPlanPart` uses, and copies the ID and the kind, size and
SHA-256 of each part into `protocol.Plan`. The fields `Secret`, `ItemKey`,
`StoredSize` and `StoredMD5` do not go to the launcher.

The plan comes from the job that the claim of the session names. The request
carries no plan ID, so a launcher cannot name the plan of another job.
