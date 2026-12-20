Issue: #4437.

## Why

**Persona: developer.** A developer runs OpenTofu jobs on runners. A runner
job registers an apply claim on the resource addresses that its plan changes.
When the runner process stops, or the host of the runner is lost, the job
does not end, and its apply claim stays `accepted`. Each later job that
registers a claim with one of the same addresses gets 409 `claim-overlap` and
ends as `blocked`. The developer starts a new job, and it is blocked again,
because the claim never ends.

The spec `concurrent-claims` already says (requirement "Release block at
claim end", scenario "Runner crash"): "a later claim over the same resource is
accepted after the lease loss". On main this is true only for a claim of the
local wrapper, which has a lease.

## Problem

Short form: problem, evidence, fix boundary, check.

- The claim of a runner job has no lease of its own. The store of jobs ends
  it in the transaction that moves its job to a terminal state
  (`updateJobRow` in `internal/store/<dialect>/state_close.go`). The claim
  expiry sweep lists only claims with no job:
  `WHERE c.state = 'accepted' AND c.job_id = '' AND c.lease_ends_at_ms > 0`
  (`ListExpiredWorkspaceClaims`, `internal/store/postgres/queries.sql` on
  main).
- `ClaimRegistry.ReleaseByJob` has no production caller. Evidence on main:

  ```
  $ git grep -n "ReleaseByJob(" origin/main -- '*.go' | grep -v "_test.go\|workspacetest"
  origin/main:pkg/workspace/claim_register.go:474:func (r *ClaimRegistry) ReleaseByJob(
  ```

- A job whose runner stopped keeps its state, and its claim stays. The state
  of such a job is a separate question (the issue says so), and this change
  does not change it.

## What Changes

- The claim expiry run, every 30 seconds, reads the jobs that hold an
  accepted apply claim in each namespace, at most 200 jobs of a namespace in
  one run, page by page over the runs. For each job, it reads the durable
  operation of the current phase. When that operation does not run, or its
  claim has no owner or expired, it calls `ReleaseByJob` with the cause
  `the durable claim of the job ended`. A job that the job store does not
  know, or a terminal job, ends its claims with the cause `the job ended`.
- Each end writes one audit entry by the server, in the transaction of the
  end, with the reason `claim ended: <cause>` and the job ID.
- A failed read of a job or of its operation keeps the claims of that job:
  the run cannot tell whether the job still runs. The next run reads it
  again. The run logs the failure with the namespace and the job ID.
- `ReleaseByJob` and `ClaimStore.EndClaimsByJob` take the cause. The
  registry, each store and the builder of the audit entry refuse a cause
  that the code did not write, with `ErrClaimInvalid`.
- `ClaimStore.ListClaimJobs` is a new read that lists the job IDs of the
  accepted claims of a namespace.
- The guides `claims` and `refused-claims` say when the claim of a runner job
  ends.

Out of scope:

- The hold of ADR 368 decision 4 ("An apply claim that ends with no final
  upload keeps its address set held"). Main has no hold, no clear with
  `unit:manage` and no force-release for any end of a claim, also not for
  the end at a terminal job that exists today. This change adds one more
  automatic end, with the same effect as the end at a terminal job. The
  hold is a separate capability with its own API, CLI, docs and e2e step.
- The state of a job after a lost runner.

Upgrade path: none. The change adds a query and no column.

## ADR check

- ADR 368 (owner-tagged, decision 4, "A fence for each apply claim (owner,
  2026-11-14)"). Current rule: "this ADR" (`docs/adr/INDEX.md`, no
  "Changed by"). Quoted lines:
  - "The apply claim of a runner job lives as long as the durable claim of
    its apply phase." The change ends the apply claim when the durable claim
    of the current phase of the job ends. It agrees.
  - "An apply claim ends at its final upload, at the end of its job, at the
    end of its lease, or by a force-release. The end is a row in the
    database." The change adds the end at the end of the lease of the
    durable claim, as a row. It agrees.
  - "An apply claim that ends with no final upload keeps its address set
    held." Not implemented on main for any end. The change does not add the
    hold and does not remove one. The decision recorded on the issue says to
    add the end and keep this rule as it is; the hold stays a separate
    change.
- ADR 302 (Milestone 8): current rule "this ADR, with ADR 368, 369". No
  decision of ADR 302 names the end of a claim of a runner job.
- ADR 280 decision 8 fixes the durable lease at 30 seconds. The change reads
  the lease and does not change it.

## Open questions

none

Questions considered:

- Which clock decides that the durable claim expired? The clock of the
  server, the same clock that the claim registry uses for the expiry of the
  claims of the local wrapper. A small skew moves the end by that skew only.
- What happens on a failed read of the job or of the operation? The claims
  stay (see above). Ending them would end the claim of a job that may still
  run, and its upload would then fail with `claim.ended`.
- What happens on a takeover of the operation by another runner before the
  run? The new durable claim is live, so the claims stay. The job keeps one
  apply claim for one apply phase.
- Is a job of another namespace live for a claim of this namespace? No. The
  claim ends with the cause `the durable claim of the job ended`.
