## 0. Review

- [ ] 0.1 Resolve the proposal questions, document the contract and check dependencies against main. Record independent security review findings before wiring.

## 1. Failing tests and implementation

- [ ] 1.1 SECURITY. Restricted admission maps to `TestOperationRestricted`. Show failure on main. When a pool starts a standard project, implement and verify that the system will run both containers as distinct non-root users with no added capabilities or persistent claim. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestOperationRestrictedDeniedAudit` for the refused variant.
- [ ] 1.2 SECURITY. Workspace continuity maps to `TestOperationFiles`. Show failure on main. When preparation generates a file, implement and verify that the system will expose it to the tool and discard the workspace before the next operation. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestOperationFilesDeniedAudit` for the refused variant.
- [ ] 1.3 SECURITY. Private controls maps to `TestOperationPrivate`. Show failure on main. When the workload starts, implement and verify that the system will keep the helper session, private files and coordinator permissions outside the workload. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestOperationPrivateDeniedAudit` for the refused variant.
- [ ] 1.4 SECURITY. Pool limits maps to `TestOperationLimits`. Show failure on main. When admission changes the selected service account, implement and verify that the system will withhold handoff and report the mismatch. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestOperationLimitsDeniedAudit` for the refused variant.

## 2. Integration

- [ ] 2.1 Use operation-settings and the separate dustpan-runner adapter. Keep dispatch off until operation-preview and operation-lifecycle pass. Verify all applicable scenarios through the real adapters and the server. Record revisions and evidence in the PR.
- [ ] 2.2 Verify the API and console agree on each result. Document the examples in the runner guide, have an operator try them and record the feedback. Run `make check` with zero findings.
