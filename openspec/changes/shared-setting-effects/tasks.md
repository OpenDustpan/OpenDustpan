## 1. Before implementation

- [ ] 1.1 Resolve the questions in proposal.md and record each decision. Complete the contract in design.md with the exact request and response examples, errors, permissions, revision and retry rules, Go ports and both store layouts that change. Check each against openspec/project.md and run `make openspec-validate`.
- [ ] 1.2 Add the named tests below before the implementation. Record the failing assertion for each scenario on main in the pull request.

## 2. Implementation and checks

- [ ] 2.1 Build the preview and confirmation for both directions. TestFreshStepImpactCounts must cover the two requirements scenario, both directions, a true zero and an unavailable count. TestFreshStepImpactStale must cover the stale revision scenario. Remove the permission check and verify TestImpactReadDenied fails on a direct request. Check the denial with TestImpactDeniedAudit.
- [ ] 2.2 Cover the owner scenario with TestSharedSettingOwners for the switch and a different shared setting. TestSharedSettingNoticeRetry must cover repeated delivery, rollback and restart. Remove the recipient check and verify TestSharedSettingWrongOwner fails. Check the refusal with TestSharedSettingDeniedAudit.
- [ ] 2.3 Update docs/guides/settings.md and docs/guides/notification-destinations.md. TestSharedSettingDialog must compare the API totals with the dialog, cancel once and save once. Check the received message as the unit owner.
- [ ] 2.9 Run the examples against a real server. Record the API answers and the Console checks in the pull request. Run `make check`, `make e2e`, `make docs-lint` and `make openspec-validate`.
