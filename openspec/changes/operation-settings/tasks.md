## 0. Review

- [ ] 0.1 Resolve the proposal questions, document the contract and check dependencies against main. Record independent security review findings before wiring.

## 1. Failing tests and implementation

- [ ] 1.1 SECURITY. Standard project maps to `TestSettingsDefault`. Show failure on main. When no overrides are selected, implement and verify that the system will use the supported tool defaults and report their origins. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestSettingsDefaultDeniedAudit` for the refused variant.
- [ ] 1.2 SECURITY. Separate sources maps to `TestSettingsSplit`. Show failure on main. When the unit selects repository commands and profile rules, implement and verify that the system will resolve the protected file and pinned rules independently without opening credentials. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestSettingsSplitDeniedAudit` for the refused variant.
- [ ] 1.3 SECURITY. Explicit source missing maps to `TestSettingsMissing`. Show failure on main. When the selected profile or protected file cannot be read, implement and verify that the system will refuse execution and name the missing source without fallback. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestSettingsMissingDeniedAudit` for the refused variant.

## 2. Integration

- [ ] 2.1 Publish the resolution contract before operation-preview and operation-job. Verify all applicable scenarios through the real adapters and the server. Record revisions and evidence in the PR.
- [ ] 2.2 Verify the API and console agree on each result. Document the examples in the runner guide, have an operator try them and record the feedback. Run `make check` with zero findings.
