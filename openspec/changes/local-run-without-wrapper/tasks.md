## 1. Live lock and holder

- [x] 1.1 Check the baseline against main and record differences in the PR.
- [x] 1.2 Test the real TFE routes with stored token IDs, repeat refusal, holder visibility, unlock and reacquisition.
- [x] 1.3 Set the local reason and report the visible acquisition ID without changing the client retry detail. Document the behavior.
- [ ] 1.4 Test real OpenTofu with a fake provider in e2e/local_run_without_wrapper_test.go, including a second plain caller, timeout and wrapper guidance. Add the wrapper hint when usable.
- [ ] 1.5 Verify the laptop guide and the full check suite.

## 2. Claim exclusion and upload safety

- [ ] 2.1 Depend on two-disjoint-claims for current claim identity and runner-job-overlapping-claim-refused for conflict semantics. Add failing e2e/claim_gate_test.go cases for both race directions and plain lock authorization.
- [ ] 2.2 Enforce atomic exclusion in SQLite and PostgreSQL. Verify the claim path separately. Refuse stale authority and cross-unit or cross-owner substitutions without disclosure.
- [ ] 2.3 Add hostile store and e2e/fence_test.go upload tests for wrong ID, absent lock, token mismatch and restored rows. Enforce binding through finalization and preserve authorized overrides.

## 3. Live runner FIFO and history

- [ ] 3.1 Add failing TestRunnerWaitsForPlainHolder in e2e/fence_test.go and TestPlainHolderFIFO in pkg/durable/runner_claimed_test.go. Check zero runner allocations and claims, shared FIFO order, restart, failover, competing callers and all entry points.
- [ ] 3.2 Implement durable admission and automatic reconsideration after release, fenced expiry and force-unlock. Removal and denial test TestPlainWaitAdmission varies permissions, gates, plan freshness, approval, binding, fence and dependency failures at each layer. Check a scoped denial reason and zero dispatch for each failure. Check one dispatch of the same eligible job on duplicate wake.
- [ ] 3.3 Define safe expiry and renewal. Test and implement fencing and exact audit on expiry and operator force-unlock with unit:write-forced and the client-encrypted switch. Reject late uploads.
- [ ] 3.4 Persist holder, interval, reason and end cause in workspace and unit history and audit. Removal and denial test TestPlainWaitRead checks holder, lock ID, lock start and cause for authorized readers, omitted hidden details and a denied audit entry for forbidden reads.
- [ ] 3.5 Add TestCancelPlainWait before implementation. Race cancellation against wake. Check no allocation after committed cancellation across restart and progress for the next waiter. Remove each permission guard and verify the test fails. Check denied audit and unchanged wait on unauthorized cancel.
- [ ] 3.6 Add TestPlainHolderWinsClaimRace in e2e/claim_gate_test.go. Verify server-bound origin at each layer. Removal and denial cases include copied reason text, wrong job and stale attempt. For a verified race, check refusal audit, 422 claim-locked, no claim or provider calls, terminal block and visible new-job request. Check no retry or successor after release or restart. Preserve manual, publish and jobless refusals without job changes.
- [ ] 3.7 Keep the queue task open until milestone 8 exit test 6 passes. Run TestRunnerWaitsForPlainHolder with plain tofu apply, real runners and a fake provider log on SQLite and PostgreSQL. Verify order for all three end causes, holder history, cancellation, stale authority, failed reads and the separate acquisition race. Document the job read, cancel, new-job request and local `-lock-timeout` in the guide.
