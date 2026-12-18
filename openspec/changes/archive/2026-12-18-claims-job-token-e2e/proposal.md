---
version: 1
---

Issue: #3921.

## Why

**Persona: runner operator.** A runner operator runs two jobs on one workspace. Each job registers its apply claim with the job token of its phase. The operator expects both disjoint claims to be accepted, and each claim to end when its job ends, so that no claim outlives its job.

The route tests cover the job token path of the claim route (`internal/api/runnerapi/claims.go`). The e2e steps on main register job token claims in `e2e/concurrent_applies_merge_history_audit_test.go` and `e2e/claim_gate_test.go`, but no step ends a job and reads its claim after the end. So the end of a job token claim at the end of its job has no end-to-end proof.

## What Changes

- NEW e2e step `TestJobTokenClaimsEndWithTheirJobs` (`e2e/claims_job_token_test.go`), on a server of each store. Two runner jobs on one workspace each get the job token of their phase through a fake runner and a fake launcher. Each registers a disjoint claim with its job token and its job ID, and both claims are accepted. The launcher of the first job finishes its phase: the first job ends, its claim ends with an end time, and the claim of the second job stays accepted. The second job then ends, and its claim ends too.
- The spec of the claim release gets a scenario for the job token path.

No product code changes. The behavior is on main: the job store ends the claims of a job in the transaction that moves the job to a terminal state.

Out of scope: the end of a claim at the lapse of the lease of a job, which waits for an owner decision.

## ADR check

**ADR 12:** each tool is supported only once the e2e suite drives it; every endpoint lands with its e2e step.
- Effect: the job token path of the claim route gets its e2e step. Conflict: none.

## Open questions

none
