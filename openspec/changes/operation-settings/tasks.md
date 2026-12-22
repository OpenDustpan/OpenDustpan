## 0. Review

- [ ] 0.1 Pin the port signatures, the status codes, the audit fields and the
  storage changes in `design.md`. Get an independent review of the contract.
  Check: the section "Open questions" of `proposal.md` reads "none" with its
  evidence, and `make openspec-validate` passes.
- [x] 0.2 Write the requested ADR. Check: ADR 438 records the changes to ADR 411
  decision 2 and ADR 417 decision 3, and rules always use the trusted source.

## 1. Failing tests and implementation

- [ ] 1.1 SECURITY. Standard project maps to `TestSettingsDefault`. Show failure on main. When no overrides are selected, implement and verify that the system will use the supported tool defaults and report their origins. Remove each enforcing guard and show the test fails. Check the denial reason and audit record of the scenario "Standard project refused" in `TestSettingsDefaultDeniedAudit`.
- [ ] 1.2 SECURITY. Separate sources maps to `TestSettingsSplit`. Show failure on main. When the unit selects repository commands and profile rules, implement and verify that the system will resolve the pinned repository file and pinned rules independently without opening credentials. Remove each enforcing guard and show the test fails. Check the denial reason and audit record of the scenario "Separate sources refused" in `TestSettingsSplitDeniedAudit`.
- [ ] 1.3 SECURITY. Explicit source missing maps to `TestSettingsMissing`. Show failure on main. When the selected profile or pinned repository file cannot be read, implement and verify that the system will refuse execution and name the missing source without fallback. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestSettingsMissingDeniedAudit`.
- [ ] 1.4 SECURITY. Proposed field outside the allowlist maps to `TestSettingsProposedFields`. Show failure on main. Send a proposed file that sets the pool, then the identity, then the network access, then a credential reference, straight to the decode of `proposedSettings`. Remove the strict decode and show the test fails. Check the denial reason, the audit record and that no trusted value replaced the field in `TestSettingsProposedFieldsDeniedAudit`.
- [ ] 1.5 SECURITY. Malformed, oversized or unknown-field file maps to `TestSettingsProposedFile`. Show failure on main. Send each hostile file straight to the boundary check. Remove the size limit, then the strict decode, and show the test fails each time. Check the denial reason and audit record in `TestSettingsProposedFileDeniedAudit`.
- [ ] 1.6 SECURITY. Path outside the repository maps to `TestSettingsProposedPath`. Show failure on main. Send `../x`, `/etc/x`, a symbolic link entry and a submodule entry straight to the path check. Remove the path check and show the test fails. Check the denial reason and audit record in `TestSettingsProposedPathDeniedAudit`.
- [ ] 1.7 SECURITY. Unreadable profile reference maps to `TestSettingsProposedProfile`. Show failure on main. Send a proposed file that names a profile of another team. Remove the decode check and show that the profile read refuses alone. Remove the profile read check and show that the decode check refuses alone. Check the denial reason and audit record in `TestSettingsProposedProfileDeniedAudit`.

- [ ] 1.8 SECURITY. Stored steps with another source maps to `TestSettingsStoredSteps`. Show failure on main. Start an operation of a unit that stores custom steps and selects another source. Remove the check and show the test fails. Check that nothing starts, that the refusal names the unit and the move command, and the audit record in `TestSettingsStoredStepsDeniedAudit`.
- [ ] 1.9 SECURITY. Block above the limit at the profile write maps to `TestProfileExecutionBlockSize`. Show failure on main. Write a profile with a block of 65,537 bytes, and one with a block of 65,536 bytes and other parts above that size. Remove the check and show the test fails. Check the audit record in `TestProfileExecutionBlockSizeDeniedAudit`.
- [ ] 1.10 SECURITY. Branch moves after the plan and "Settings of the plan cannot be read" map to `TestSettingsApplyCommit`. Show failure on main. Move the branch after the plan and check that the apply uses the commit SHA of its plan. Then remove that commit from the Git host and check the refusal with no fallback. Check the audit record in `TestSettingsApplyCommitDeniedAudit`.
- [ ] 1.11 SECURITY. Move to a profile that the unit does not select maps to `TestSettingsMoveSteps`. Show failure on main. Check that the command needs a target profile and gives the warning when the unit does not select it. Send the move without the action on the profile and without the action on the unit. Remove each check and show the test fails. Check the audit record in `TestSettingsMoveStepsDeniedAudit`.
- [ ] 1.12 SECURITY. Pinned branch without protection maps to `TestSettingsRequireProtected`. Show failure on main. Check that the setting is off by default and that the API shows its effective value and the protection status of the branch. Turn it on, and check the refusal for a branch with no protection and for a status that the server cannot read. Remove the check and show the test fails. Check the audit record in `TestSettingsRequireProtectedDeniedAudit`.
- [ ] 1.13 SECURITY. Pinned file that is not valid maps to `TestSettingsPinnedFile`. Show failure on main. Send a pinned file above the limit and one with an unknown field. Remove each check and show the test fails. Check the audit record in `TestSettingsPinnedFileDeniedAudit`.

## 2. Integration

- [ ] 2.1 Publish the resolution contract before operation-preview and operation-job. Verify the scenarios through the real adapters and the server. Check: the e2e step `TestE2EExecutionSettings` in `e2e/` passes against the real binary over TLS.
- [ ] 2.2 Add the section "Execution settings" to `docs/guides/runners.md` with each error and the one command that helps. Have an operator follow it and record the feedback in the pull request. Check: `make docs-lint` and `make docs-commands-check` pass.
- [ ] 2.3 Add the term "Execution settings" to `GLOSSARY.md` with its _Avoid_ line. Check: `make docs-lint` passes and the term is in `GLOSSARY.md`.
- [ ] 2.4 Check: `make check` passes with zero findings.
