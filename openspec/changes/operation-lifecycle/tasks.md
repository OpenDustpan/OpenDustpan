## 0. Review

- [ ] 0.1 Pin the port signatures, the status codes, the audit fields and the storage changes in `design.md`, and get an independent review of the contract. Check: the section "Open questions" of `proposal.md` reads "none" with its evidence, and `make openspec-validate` passes.

   Verify the contract against these cases before closing the review.

   - For apply and destroy, compare failure before the recorded start,
     inside the fence and during cleanup after the signed result. Check
     retry and lock release, an unknown outcome with and without context
     and audited force-unlock, then result retention and cleanup logging.
     Check that a signed result with evidence that disagrees cannot prove success.
   - Check immediate revocation of the job token and step credentials on
     confirmed pod termination. No change exists yet for the token at a cancel; issue #4843 tracks it.
     With the pod still running, check coordinator and server restarts
     and transient cluster API errors from each. Expect no outcome change
     or revocation from the outage alone.
   - Include added containers in termination evidence. Check a running
     sidecar, all containers terminated, confirmed UID absence and an API
     read error. A workload report alone must fail.
   - Check the API default of 5 minutes, both grace limits (30 seconds and
     30 minutes) and values outside them. Use a test clock to check the
     signal, grace and replacement pod identity. Include a pool change,
     node loss during grace and a pod stuck in termination.
   - Check UID absence before the 15-minute deadline and missing confirmation
     at expiry across takeover for apply and destroy. Include missing
     results and logs. Check revocation and lock state before a plan retry.
   - Send a late result, log and state write during the wait, at an
     unconfirmed end and after unlock. For each refusal, check the exact
     response, no side effects and one denied audit entry with scope and
     reason. Check the actor and reason for each automatic action.
   - For an unknown outcome, check the evidence display, retained lock,
     replay refusal, separate high-severity event and both banners until
     audited force-unlock.

## 1. Failing tests and implementation

- [ ] 1.1 SECURITY. Helper failure maps to `TestOperationPeer`. Show failure on main. When the helper disappears during a command, implement and verify that the system will stop the workload within the agreed bound and refuse success even if the Job reports Complete. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestOperationPeerDeniedAudit`.
- [ ] 1.2 SECURITY. Workload failure maps to `TestOperationExit`. Show failure on main. When the workload exits 43 and the helper exits zero, implement and verify that the system will report a failed operation with the tool exit status. Remove each enforcing guard and show the test fails. Check the audit record of "Success without evidence" in `TestOperationExitDeniedAudit`.
- [ ] 1.3 SECURITY. Success without evidence maps to `TestOperationEvidence`. Show failure on main. Send a record with no result, and a record whose termination evidence disagrees with the result, straight to the constructor of `completionRecord`. Expect no refusal for incomplete logs and for missing termination evidence, and check that the record keeps both states. Remove the check and show the test fails. Check the audit record in `TestOperationEvidenceDeniedAudit`.
- [ ] 1.4 SECURITY. Duplicate pod maps to `TestOperationDuplicate`. Show failure on main. When two pods request the same invocation, implement and verify that the system will bind only one pod and refuse the second start. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestOperationDuplicateDeniedAudit`.
- [ ] 1.5 SECURITY. Forged or replayed result maps to `TestOperationResultAuth`. Show failure on main. Send a forged message and a replayed message straight to the result check. Remove the check and show the test fails. Check the audit record in `TestOperationResultAuthDeniedAudit`.
- [ ] 1.6 SECURITY. Result for another claim or pod maps to `TestOperationResultBinding`. Show failure on main. Send a result for another claim and for another pod UID to the message check, and then straight to the constructor of `completionRecord`. Remove each check and show that the other refuses alone. Check the audit record in `TestOperationResultBindingDeniedAudit`.
- [ ] 1.7 SECURITY. Cancellation maps to `TestOperationCancel`. Show failure on main. When a user cancels a running operation, implement and verify that the system will signal the workload, wait for the grace of the pool, delete the Job with its UID as a precondition and verify termination before releasing its environment. Remove each enforcing guard and show the test fails. Check the audit record of "Cancellation refused" in `TestOperationCancelDeniedAudit`. The refusal of new steps and credentials at the cancel (ADR 439 decision 12) is not in this change. Issue #4843 tracks it.
- [ ] 1.8 SECURITY. Uncertain termination maps to `TestOperationUnknown`. Show failure on main. When no signed result arrives before the stored deadline of a changing command, also when the pod is gone, implement and verify that the system will report the outcome unknown with its reason, keep the state lock and prevent replay even after takeover. Remove each enforcing guard and show the test fails. Check the audit record of the refused replay in `TestOperationUnknownDeniedAudit`.
- [ ] 1.9 Cleanup fails after the result and "Logs fail after the result" map to `TestOperationResultKept`. Show failure on main. When the signed result arrives and then the cleanup or the logs fail, check that the outcome stays, that the server records the failure and that the API shows the incomplete logs. "No evidence after the result" maps to the same test: send the signed result and no evidence of termination, and check that the outcome stays and that the environment is not released.
- [ ] 1.10 Deadline of the wait maps to `TestOperationWaitDeadline`. Show failure on main. Check with a test clock that the wait starts at the expiry of the lease, also for a node that disappears during a cancel, and that the stored deadline does not move at a restart or a takeover.
- [ ] 1.11 SECURITY. Grace outside the range maps to `TestPoolCancelGrace`. Show failure on main. Check 30 seconds and 30 minutes, and refuse 29 seconds and 30 minutes 1 second. Check that a timeout of a step uses the same grace, that a step that ends sooner ends the wait, and that the claim ends at the grace plus 2 minutes. Remove the check and show the test fails. Check the audit record in `TestPoolCancelGraceDeniedAudit`.
- [ ] 1.12 Plan on a lost node maps to `TestOperationPlanNodeLoss`. Show failure on main. Check that the server ends the claim, then releases its lock, and then allows a new run, and that a stop between two of these steps leaves no free lock with a live claim.
- [ ] 1.13 SECURITY. Pod ended maps to `TestOperationRevokeAtEnd`. Show failure on main. Check that the confirmed end of the pod revokes the job token and the step credentials, each one alone. Remove each revocation and show the test fails. Check the denied audit entry of a later use in `TestOperationRevokeAtEndDeniedAudit`.
- [ ] 1.14 Transient cluster error maps to `TestOperationTransientError`. Show failure on main. Check that an API timeout, a coordinator restart and a server restart inside the lease change no outcome and revoke nothing.
- [ ] 1.15 Failure before the start maps to `TestOperationBeforeStart`. Show failure on main. Check that the job fails, that the state lock is released and that the job can run again.
- [ ] 1.16 SECURITY. Late message maps to `TestOperationLateMessage`. Show failure on main. Send a log and a state write after the lease, and a result after the deadline. Remove each check and show the test fails. Check one denied audit entry for each in `TestOperationLateMessageDeniedAudit`.
- [ ] 1.17 SECURITY. Foreign Job maps to `TestOperationForeignJob`. Show failure on main. Remove the comparison and show that the UID precondition refuses alone, then the reverse. Check the audit record in `TestOperationForeignJobDeniedAudit`.
- [ ] 1.18 Alert maps to `TestOperationUnknownAlert`. Show failure on main. Check the separate event with a high severity, both banners, and that the audited force-unlock clears both. For Pulumi, check that a successful cancel of the update writes an audit entry and clears both.
- [ ] 1.19 SECURITY. Helper limits maps to `TestHelperLimits`. Show failure on main. Check the number and the total size of the reads, the rate of refused connections and the size of the checkout volume. Remove each limit and show the test fails. Check the audit record in `TestHelperLimitsDeniedAudit`.
- [ ] 1.20 SECURITY. Refusal outside a session maps to `TestOperationRefusalNoSession`. Show failure on main. Check the entry at the release of the claim, and at the expiry of the lease when the coordinator does not answer. Remove each writer of the entry and show the test fails. Check the audit record in `TestOperationRefusalNoSessionDeniedAudit`.
- [ ] 1.21 SECURITY. Result after the lease maps to `TestOperationResultAfterLease`. Show failure on main. End the lease, then send the result while a second runner tries to take the claim, and check that exactly one of them wins. Send the result of another claim, and a result after a force-unlock, and check each refusal. Check that each other path of the expired session answers `claim-lost`. Check that the lock is still held after the deadline, until a person releases it. Remove each check and show the test fails. Check the audit record in `TestOperationResultAfterLeaseDeniedAudit`.
- [ ] 1.22 SECURITY. Release without the action maps to `TestOperationUnknownRelease`. Show failure on main. Release the lock of an unknown outcome with only `unit:write`, for each tool. Remove each check and show the test fails. Check that `pulumi cancel` shows the refusal, and that a cancel of an update that runs normally keeps `unit:write`. Check the audit record in `TestOperationUnknownReleaseDeniedAudit`.
- [ ] 1.23 SECURITY. "Lock after a late result" maps to `TestOperationLateResultKeepsLock`. Show failure on main. Accept a result after the lease and check that the outcome is recorded, that the lock stays held, that the job shows the time of the result and each refused state write, and that the alert and both banners appear. Release the lock with only `unit:write` and check the refusal. Remove each guard and show the test fails. Check the denied audit entry in `TestOperationLateResultDeniedAudit`.
- [ ] 1.24 "Result after the force-unlock" maps to `TestOperationResultAfterUnlock`. Show failure on main. Check that the result changes no state, no lock and no outcome, and that the audit entry has the reported outcome.
- [ ] 1.25 "Job document of an unknown outcome", "Canceled job", "Code in the job document" and "Job that a restore rolled back" map to `TestOperationJobDocument`. Show failure on main. Check the field of the outcome next to the state `failed`, the field of the held lock before and after the release, who canceled the job the reason of a cancel of a running job, the field of a code, and the mark of a restore for a job with and without its operation.

## 2. Integration

- [ ] 2.1 Test operation-job and both adapters together with real cancellation and coordinator restart. Check: the e2e step `TestE2EOperationLifecycle` in `e2e/` passes with a cancel and a coordinator restart.
- [ ] 2.1a From `operation-job` task 2.1. Use operation-settings and the separate dustpan-runner adapter to create the pod of an operation. Build the two parts of the pod that main does not have, as rules 2 and 6 of `openspec/changes/archive/2026-12-21-operation-job/design.md` and its section on the handoff socket say:
  - The supervisor, which is process 1 of the workload. It reads the file system type of the secrets volume before it asks for a credential. If the volume is not in memory, it reports that on the handoff socket and asks for nothing. It writes the credentials of a step to the secrets volume and deletes them when the step ends. It ends the processes of each step before the next step, and gives the output of each step to the helper.
  - The start of the handoff server in the helper. `newHandoffServer` in `pkg/launcher/run/handoffsrv.go` has no production caller. The helper starts each step, gives credentials only during a step of the role `tool`, asks for the check of the admitted pod again before each delivery, and ends with exit code 67 after the report of a volume that is not in memory.
  Keep dispatch off until operation-preview and operation-lifecycle pass. When dispatch is on, remove the statements that no user can start a job in this pod yet from `docs/guides/runners.md`, `docs/guides/runner-pools.md`, `docs/reference/runner-api.md`, and the Purpose of `openspec/specs/operation-job/spec.md` and of `openspec/specs/operation-pod-check/spec.md`. Check: the e2e step `TestE2EOperationPod` in `e2e/` passes on a cluster with Restricted admission. A test sends a secrets volume that is not in memory straight to the supervisor, and a test finds no credential of a step after the step ends.
- [ ] 2.2 Correct the values of 10 minutes, 10 seconds and 12 minutes in `docs/reference/launcher.md` and `docs/reference/runner-api.md`. Add the section "The end of an operation" to `docs/guides/runners.md` with each outcome, each refusal and the one command that helps. Say that an apply now gets 5 minutes after a cancel and not 10, and how to raise the grace of the pool. Have an operator follow it and record the feedback in the pull request. Check: `make docs-lint` and `make docs-commands-check` pass.
- [ ] 2.3 Check: `make check` passes with zero findings.
