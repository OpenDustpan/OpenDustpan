## 0. Review

- [ ] 0.1 Apply the [19 December decisions and correction](proposal.md#what-changes).
  Check [item 1 of the 21 December decision](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7911121388).
  Check that protection defaults to off. Check that the API shows the effective
  setting and whether the pinned branch is protected.
  Resolve the remaining file, profile and command questions. Pin the contract
  in `design.md`. Check the [independent review](proposal.md#open-questions)
  against the final contract and resolve all findings. Verify that "Open questions" in
  `proposal.md` reads "none" with evidence and that `make openspec-validate`
  passes.

- [ ] 0.2 When this work is built, write the [requested ADR](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871835776).
  Check the change to ADR 411 decision 2 against the owner correction and
  ADRs 417 and 418. Record the change to the protected revision requirement
  in ADR 417 decision 3 for pinned execution settings.
  Verify that rules always use the trusted source.

## 1. Failing tests and implementation

- [ ] 1.1 SECURITY. Standard project maps to `TestSettingsDefault`. Show failure on main. When no overrides are selected, implement and verify that the system will use the supported tool defaults and report their origins. Remove each enforcing guard and show the test fails. Check the denial reason and audit record of the scenario "Standard project refused" in `TestSettingsDefaultDeniedAudit`.
- [ ] 1.2 SECURITY. Separate sources maps to `TestSettingsSplit`. Show failure on main. When the unit selects repository commands and profile rules, implement and verify that the system will resolve the pinned repository file and pinned rules independently without opening credentials. Remove each enforcing guard and show the test fails. Check the denial reason and audit record of the scenario "Separate sources refused" in `TestSettingsSplitDeniedAudit`.
- [ ] 1.3 SECURITY. Explicit source missing maps to `TestSettingsMissing`. Show failure on main. When the selected profile or pinned repository file cannot be read, implement and verify that the system will refuse execution and name the missing source without fallback. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestSettingsMissingDeniedAudit`.
- [ ] 1.4 SECURITY. Proposed field outside the allowlist maps to `TestSettingsProposedFields`. Show failure on main. Send a proposed file that sets the pool, then the identity, then the network access, then a credential reference, straight to the decode of `proposedSettings`. Remove the strict decode and show the test fails. Check the denial reason, the audit record and that no trusted value replaced the field in `TestSettingsProposedFieldsDeniedAudit`.
- [ ] 1.5 SECURITY. Malformed, oversized or unknown-field file maps to `TestSettingsProposedFile`. Show failure on main. Send each hostile file straight to the boundary check. Remove the size limit, then the strict decode, and show the test fails each time. Check the denial reason and audit record in `TestSettingsProposedFileDeniedAudit`.
- [ ] 1.6 SECURITY. Path outside the repository maps to `TestSettingsProposedPath`. Show failure on main. Send `../x`, `/etc/x`, a symbolic link entry and a submodule entry straight to the path check. Remove the path check and show the test fails. Check the denial reason and audit record in `TestSettingsProposedPathDeniedAudit`.
- [ ] 1.7 SECURITY. Unreadable profile reference maps to `TestSettingsProposedProfile`. Show failure on main. Send a proposed file that names a profile of another team. Remove the decode check and show that the profile read refuses alone. Remove the profile read check and show that the decode check refuses alone. Check the denial reason and audit record in `TestSettingsProposedProfileDeniedAudit`.

## 2. Integration

- [ ] 2.1 Publish the resolution contract before operation-preview and operation-job. Verify the scenarios through the real adapters and the server. Check: the e2e step `TestE2EExecutionSettings` in `e2e/` passes against the real binary over TLS.
- [ ] 2.2 Add the section "Execution settings" to `docs/guides/runners.md` with each error and the one command that helps. Have an operator follow it and record the feedback in the pull request. Check: `make docs-lint` and `make docs-commands-check` pass.
- [ ] 2.3 Add the term "Execution settings" to `GLOSSARY.md` with its _Avoid_ line. Check: `make docs-lint` passes and the term is in `GLOSSARY.md`.
- [ ] 2.4 Check: `make check` passes with zero findings.
