## 0. Review

- [ ] 0.1 Get the answers to the open questions of the proposal and pin the contract in `design.md`. Check: the section "Open questions" of `proposal.md` reads "none" with its evidence, and `make openspec-validate` passes.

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
- [ ] 2.2 Add the section "The end of an operation" to `docs/guides/runners.md` with each outcome, each refusal and the one command that helps. Have an operator follow it and record the feedback in the pull request. Check: `make docs-lint` and `make docs-commands-check` pass.
- [ ] 2.3 Check: `make check` passes with zero findings.
