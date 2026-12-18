## 1. Check the rule in the write transaction

- [x] 1.1 Add the rule `signinpath.Rule` and its reader port, with the table of hostile cases. Test: `go test ./internal/signinpath/ -run 'TestSignInPathCheck|TestSettingGuard|TestSignInPathStaticOff|TestCheckWrite'`.
- [x] 1.2 Add `setting.Guard`, call it in `setting.Change` before the write, and give the settings service of the server the guard of the rule. Removal test: `go test ./pkg/setting/ -run TestChangeRunsTheGuards`; conformance: `TestRestoreConformance/a_settings_change_applies_the_sign-in_path_rule_in_its_transaction` on SQLite and PostgreSQL.
- [x] 1.3 Apply the rule in the transaction of the provider update that disables, the disable and the delete, on both dialects. Removal test and race: `TestRestoreConformance/a_disable,_an_update_and_a_delete_of_the_last_provider_apply_the_sign-in_path_rule` and `TestRestoreConformance/a_concurrent_settings_change_and_provider_disable_leave_a_sign-in_path`; the admin passes the rule: `go test ./pkg/session/ -run TestProviderAdminPassesTheSignInPath`.
- [x] 1.4 Map a refusal of the store to 409 or 400 with `local-user.no-sign-in-path` and a denied entry. Test: `go test ./internal/api/server/ -run 'CheckedInTheTransaction|TestProviderLockoutError|TestSettingsErrorOfTheSignInPath'`.

## 2. Refuse the start

- [x] 2.1 Refuse a start with a static `"false"` and no identity provider, fail closed on a read error, and write a denied entry. Test: `go test ./pkg/dustpan/ -run 'TestRefuseSignInLockout|TestSignInPath'`.

## 3. Refuse the restore

- [x] 3.1 Apply the rule in the restore swap on both dialects and refuse as corrupt. Test: `TestRestoreConformance/a_swap_refuses_a_backup_with_no_sign-in_path_as_corrupt`.
- [x] 3.2 Store the text of the rule and write a denied end entry. Test: `TestRestoreConformance/a_restore_of_a_backup_with_no_sign-in_path_fails_with_the_rule_and_a_denied_entry`, `go test ./pkg/backup/ -run 'TestRestoreRefusalOfTheSignInPath|TestSwapDecisionCarriesTheSignInPath'`.

## 4. Document

- [x] 4.1 Describe the check in the transaction, the refused start and the refused restore in the settings guide and the local users guide. Check: `make docs-lint`.
