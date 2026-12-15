## 0. Review

- [ ] 0.1 Resolve the proposal questions, document the contract and check dependencies against main. Record independent security review findings before wiring.

## 1. Failing tests and implementation

- [ ] 1.1 SECURITY. Helper failure maps to `TestOperationPeer`. Show failure on main. When the helper disappears during a command, implement and verify that the system will stop the workload within the agreed bound and refuse success even if the Job reports Complete. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestOperationPeerDeniedAudit` for the refused variant.
- [ ] 1.2 SECURITY. Workload failure maps to `TestOperationExit`. Show failure on main. When the workload exits 43 and the helper exits zero, implement and verify that the system will report a failed operation with the tool exit status. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestOperationExitDeniedAudit` for the refused variant.
- [ ] 1.3 SECURITY. Duplicate pod maps to `TestOperationDuplicate`. Show failure on main. When two pods request the same invocation, implement and verify that the system will bind only one pod and refuse the second start. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestOperationDuplicateDeniedAudit` for the refused variant.
- [ ] 1.4 SECURITY. Cancellation maps to `TestOperationCancel`. Show failure on main. When a user cancels a running operation, implement and verify that the system will revoke grants, interrupt the workload and verify termination before releasing its environment. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestOperationCancelDeniedAudit` for the refused variant.
- [ ] 1.5 SECURITY. Uncertain termination maps to `TestOperationUnknown`. Show failure on main. When a node disappears after the recorded start of a changing command, implement and verify that the system will report uncertainty and prevent replay even after takeover. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestOperationUnknownDeniedAudit` for the refused variant.

## 2. Integration

- [ ] 2.1 Test operation-job and both adapters together with real cancellation and coordinator restart. Verify all applicable scenarios through the real adapters and the server. Record revisions and evidence in the PR.
- [ ] 2.2 Verify the API and console agree on each result. Document the examples in the runner guide, have an operator try them and record the feedback. Run `make check` with zero findings.
