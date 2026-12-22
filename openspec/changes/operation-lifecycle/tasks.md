## 0. Review

- [ ] 0.1 Keep the [owner decisions](proposal.md#owner-decisions-on-4843) in the contract. Resolve the [open questions](proposal.md#open-questions), including result authentication, record independent review of the answers and pin the remaining contract in `design.md`. Check: the section "Open questions" of `proposal.md` reads "none" with its evidence, and `make openspec-validate` passes.

   Verify the contract against these cases before closing the review.

   - For apply and destroy, compare failure before the recorded start,
     inside the fence and during cleanup after the signed result. Check
     retry and lock release, an unknown outcome with and without context
     and audited force-unlock, then result retention and cleanup logging.
     Check that a signed result alone cannot prove success.
   - Check immediate revocation of the job token and step credentials
     separately on user cancellation and confirmed pod termination.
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
   - For "end not confirmed", check the evidence display, retained lock,
     replay refusal, separate high-severity event and both banners until
     audited force-unlock.

## 1. Failing tests and implementation

- [ ] 1.1 SECURITY. Helper failure maps to `TestOperationPeer`. Show failure on main. When the helper disappears during a command, implement and verify that the system will stop the workload within the agreed bound and refuse success even if the Job reports Complete. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestOperationPeerDeniedAudit`.
- [ ] 1.2 SECURITY. Workload failure maps to `TestOperationExit`. Show failure on main. When the workload exits 43 and the helper exits zero, implement and verify that the system will report a failed operation with the tool exit status. Remove each enforcing guard and show the test fails. Check the audit record of "Success without evidence" in `TestOperationExitDeniedAudit`.
- [ ] 1.3 SECURITY. Success without evidence maps to `TestOperationEvidence`. Show failure on main. Remove each piece of evidence in turn and send the rest straight to the constructor of `completionRecord`. Remove the check and show the test fails. Check the audit record in `TestOperationEvidenceDeniedAudit`.
- [ ] 1.4 SECURITY. Duplicate pod maps to `TestOperationDuplicate`. Show failure on main. When two pods request the same invocation, implement and verify that the system will bind only one pod and refuse the second start. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestOperationDuplicateDeniedAudit`.
- [ ] 1.5 SECURITY. Forged or replayed result maps to `TestOperationResultAuth`. Show failure on main. Send a forged message and a replayed message straight to the result check. Remove the check and show the test fails. Check the audit record in `TestOperationResultAuthDeniedAudit`.
- [ ] 1.6 SECURITY. Result for another claim or pod maps to `TestOperationResultBinding`. Show failure on main. Send a result for another claim and for another pod UID to the message check, and then straight to the constructor of `completionRecord`. Remove each check and show that the other refuses alone. Check the audit record in `TestOperationResultBindingDeniedAudit`.
- [ ] 1.7 SECURITY. Cancellation maps to `TestOperationCancel`. Show failure on main. When a user cancels a running operation, implement and verify that the system will revoke grants, interrupt the workload and verify termination before releasing its environment. Remove each enforcing guard and show the test fails. Check the audit record of "Cancellation refused" in `TestOperationCancelDeniedAudit`.
- [ ] 1.8 SECURITY. Uncertain termination maps to `TestOperationUnknown`. Show failure on main. When a node disappears after the recorded start of a changing command, implement and verify that the system will report uncertainty and prevent replay even after takeover. Remove each enforcing guard and show the test fails. Check the audit record of the refused replay in `TestOperationUnknownDeniedAudit`.

## 2. Integration

- [ ] 2.1 Test operation-job and both adapters together with real cancellation and coordinator restart. Check: the e2e step `TestE2EOperationLifecycle` in `e2e/` passes with a cancel and a coordinator restart.
- [ ] 2.1a From `operation-job` task 2.1. Use operation-settings and the separate dustpan-runner adapter to create the pod of an operation. Build the two parts of the pod that main does not have, as rules 2 and 6 of `openspec/changes/archive/2026-12-21-operation-job/design.md` and its section on the handoff socket say:
  - The supervisor, which is process 1 of the workload. It reads the file system type of the secrets volume before it asks for a credential. If the volume is not in memory, it reports that on the handoff socket and asks for nothing. It writes the credentials of a step to the secrets volume and deletes them when the step ends. It ends the processes of each step before the next step, and gives the output of each step to the helper.
  - The start of the handoff server in the helper. `newHandoffServer` in `pkg/launcher/run/handoffsrv.go` has no production caller. The helper starts each step, gives credentials only during a step of the role `tool`, asks for the check of the admitted pod again before each delivery, and ends with exit code 67 after the report of a volume that is not in memory.
  Keep dispatch off until operation-preview and operation-lifecycle pass. When dispatch is on, remove the statements that no user can start a job in this pod yet from `docs/guides/runners.md`, `docs/guides/runner-pools.md`, `docs/reference/runner-api.md`, and the Purpose of `openspec/specs/operation-job/spec.md` and of `openspec/specs/operation-pod-check/spec.md`. Check: the e2e step `TestE2EOperationPod` in `e2e/` passes on a cluster with Restricted admission. A test sends a secrets volume that is not in memory straight to the supervisor, and a test finds no credential of a step after the step ends.
- [ ] 2.2 Add the section "The end of an operation" to `docs/guides/runners.md` with each outcome, each refusal and the one command that helps. Have an operator follow it and record the feedback in the pull request. Check: `make docs-lint` and `make docs-commands-check` pass.
- [ ] 2.3 Check: `make check` passes with zero findings.
