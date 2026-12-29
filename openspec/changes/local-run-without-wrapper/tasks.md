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

- [ ] 3.1 After 2.2, test a real runner waiting before claim acquisition in e2e/fence_test.go and FIFO order in pkg/durable/runner_claimed_test.go. Cover restart, failover, competing callers and all entry points.
- [ ] 3.2 Implement durable admission and automatic continuation on release, expiry and force-unlock. Depend on strict-case-takes-turns for the separate automatic successor after a terminal blocked claim. Test the boundary against duplicate admission.
- [ ] 3.3 Define safe expiry and renewal. Test and implement fencing and exact audit on expiry and operator force-unlock with unit:write-forced and the client-encrypted switch. Reject late uploads.
- [ ] 3.4 Test and persist holder, interval, reason and end cause in workspace and unit history and audit. Show the authorized holder, lock ID and cause in wait records.
- [ ] 3.5 Verify automatic continuation for all three end causes with real runners and both stores, including failed dependency reads and stale authority.
