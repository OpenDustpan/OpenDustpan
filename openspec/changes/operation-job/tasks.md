## 0. Review

- [x] 0.1 Get the answers to the open questions of the proposal and pin the contract in `design.md`. Check: the section "Open questions" of `proposal.md` reads "none" with its evidence, and `make openspec-validate` passes.

## 1. Failing tests and implementation

- [x] 1.1 SECURITY. Restricted admission maps to `TestOperationRestricted`. Show failure on main. When a pool starts a standard project, implement and verify that the system will run both containers as distinct non-root users with no added capabilities or persistent claim. Remove each enforcing guard and show the test fails. Check the audit record of "Template with a shared or host namespace" in `TestOperationRestrictedDeniedAudit`.
- [x] 1.2 SECURITY. Template with a shared or host namespace maps to `TestOperationTemplate`. Show failure on main. Send each hostile field straight to `launcher.NewOperationPod`. Remove each refusal and show the test fails. Check the audit record in `TestOperationTemplateDeniedAudit`.
- [ ] 1.3 SECURITY. Workspace continuity maps to `TestOperationFiles`. Show failure on main. When preparation generates a file, implement and verify that the system will expose it to the tool and discard the workspace before the next operation. Remove each enforcing guard and show the test fails. Check the audit record of "Workspace reuse refused" in `TestOperationFilesDeniedAudit`.
- [x] 1.4 SECURITY. Private controls maps to `TestOperationPrivate`. Show failure on main. When the workload starts, implement and verify that the system will keep the helper session, private files and coordinator permissions outside the workload. Remove each enforcing guard and show the test fails. Check the audit record of "Private volume in the workload" in `TestOperationPrivateDeniedAudit`.
- [ ] 1.5 SECURITY. Secrets volume not in memory maps to `TestOperationSecretsVolume`. Show failure on main. Give the helper a disk-backed secrets volume. Remove the memory check and show the test fails. Check exit code 67, no handoff and the audit record in `TestOperationSecretsVolumeDeniedAudit`.
- [ ] 1.6 SECURITY. Credential of an earlier step maps to `TestOperationStepCredentials`. Show failure on main. Run two steps and look for the credential of the first in the second, and for any credential on the checkout volume. Remove the deletion at the end of the step and show the test fails. Check the audit record of the refused read in `TestOperationStepCredentialsDeniedAudit`.
- [ ] 1.7 SECURITY. Hostile file on the shared volume maps to `TestOperationSharedVolume`. Show failure on main. Put a symbolic link to the private volume, a hard link, a FIFO and an oversized file in place of a result file, and send each straight to the helper read. Remove the `os.Root` read, then each check, and show the test fails each time. Check the audit record in `TestOperationSharedVolumeDeniedAudit`.
- [x] 1.8 SECURITY. Pool limits maps to `TestOperationLimits`. Show failure on main. When admission changes the selected service account, implement and verify that the system will withhold handoff and report the mismatch. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestOperationLimitsDeniedAudit`.
- [x] 1.9 SECURITY. Default service account for a preview maps to `TestOperationPreviewIdentity`. Show failure on main. Send a preview of an untrusted ref with no service account and with an unflagged one straight to the coordinator, as if the decision of operation-preview failed. Remove the check and show the test fails. Check the audit record in `TestOperationPreviewIdentityDeniedAudit`.

- [ ] 1.10 SECURITY. Handoff socket peer refused maps to `TestOperationHandoffSocket`. Show failure on main. Connect with another user ID, a wrong key, a long key, no key, and outside a step of the role `tool`. Remove each check and show the test fails. Check the audit record in `TestOperationHandoffSocketDeniedAudit`.
- [x] 1.11 SECURITY. Evidence of termination maps to `TestOperationPodEnded`. Show failure on main. Send each read straight to `launcher.CheckPodEnded`. Remove each check and show the test fails.

## 2. Integration

- [ ] 2.1 Use operation-settings and the separate dustpan-runner adapter. Keep dispatch off until operation-preview and operation-lifecycle pass. Check: the e2e step `TestE2EOperationPod` in `e2e/` passes on a cluster with Restricted admission.
- [ ] 2.2 Add the section "The pod of an operation" to `docs/guides/runners.md` with each refusal and the one command that helps. Have an operator follow it and record the feedback in the pull request. Check: `make docs-lint` and `make docs-commands-check` pass.
- [x] 2.3 Add the terms "Helper", "Workload", "Supervisor" and "Invocation" to `GLOSSARY.md`, each with its _Avoid_ line. Check: `make docs-lint` passes and each term is in `GLOSSARY.md`.
- [ ] 2.4 Check: `make check` passes with zero findings.
