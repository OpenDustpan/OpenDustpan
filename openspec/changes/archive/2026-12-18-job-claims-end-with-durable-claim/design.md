## Structure

The cause of an automatic end is a fixed set of texts of the code, and
`workspace.ValidClaimEndCause` is the one place that lists it. No structure of
Go can make a `string` parameter hold only those values without a new type at
each call site of the stores, and the stores pass the cause from a SQL row
path where the text must stay a string. So the registry, each store and
`workspace.ClaimEndEntry` check the cause, each with its own test that sends
a cause that the code did not write straight to that layer.

The liveness of the run of a job (`phaseClaimLive` in `pkg/dustpan`) reads
only ports: the job store and the durable store. That read and the end of the
claims are two transactions, so each SQL adapter checks the run again in the
transaction of `EndClaimsByJob` (`jobPhaseClaimLive`), at the clock of the
store, and holds the rows of the job and of its operation until the end
commits. A renewal or a takeover between the read and the end, or a server
clock that runs ahead of the clock of the store, then cannot end the claim of
a live run. No new query joins the
tables of jobs, durable operations and claims, so the claim port stays
tool-neutral and does not know jobs.

## Contract

Port `workspace.ClaimStore` (`pkg/workspace/claim_store.go`):

```go
ListClaimJobs(ctx context.Context, ns namespace.Name, after string, limit int) ([]string, error)
EndClaimsByJob(ctx context.Context, fence namespace.Fence, jobID, cause string, at time.Time) (int, error)
```

- `ListClaimJobs` returns the distinct job IDs of the accepted claims of the
  workspaces of `ns`, ascending, greater than `after`, at most `limit`. A
  limit below 1 returns an empty, non-nil list. A claim with no job is never
  listed.
- `EndClaimsByJob` returns an error that matches `workspace.ErrClaimInvalid`
  and ends nothing for a cause that `ValidClaimEndCause` refuses
  (conformance case "release by job refuses an unknown cause",
  `pkg/workspace/workspacetest/claims.go`).

Registry `*workspace.ClaimRegistry` (`pkg/workspace/claim_register.go`):

```go
ClaimJobs(ctx context.Context, ns namespace.Name, after string, limit int) ([]string, error)
ReleaseByJob(ctx context.Context, fence namespace.Fence, jobID, cause string, now time.Time) (int, error)
```

Causes (`pkg/workspace/claim_end.go`):

```go
const ClaimEndedByJob = "the job ended"
const ClaimEndedByExpiry = "the lease expired"
const ClaimEndedByLostRun = "the durable claim of the job ended"
func ValidClaimEndCause(cause string) bool
```

Stored schema: no change. New query `ListWorkspaceClaimJobs` in
`internal/store/postgres/queries.sql` and `internal/store/sqlite/queries.sql`.

Audit entry of an end: action `unit:claim-register`, subject `@server`,
object ID the claim ID, job ID the job, reason `claim ended: <cause>`.
