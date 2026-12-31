## 1. Build

- [x] 1.1 The rule in `NeedsOf` and `NeedsKeyed` for the connection, the repository and the branch, with and without a default connection. Removal tests: `TestNeedsOf`, `TestNeedsOfClearsCodeLocationFields`, `TestNeedsKeyed`, `TestPutRefusesCodeLocationChangesWithoutTheUseAction` and, for the replay, `TestKeyedReplayAfterALostActionIsRefused`. Denial entry tests: `TestPutOfARepositoryNeedsTheUseAction` and `TestHandlerRefusesCodeLocationChangesWithoutTheUseAction`.
- [x] 1.2 A write that keeps the connection, the repository and the branch needs no action. Tests: `TestPutKeepingCodeLocationNeedsNoUseAction` and `TestHandlerKeepsCodeLocationNeedsNoUseAction`.
- [x] 1.3 The reference page. Check: `make docs-lint`.
- [x] 1.4 An end-to-end step in `e2e/unit_settings_test.go`: a caller with only `unit:manage` gets 403 for another repository, another branch and a connection, and the answer names the field and no connection. Check: `make e2e`.
- [x] 1.5 The 403 names the action, the field and who can grant it, and the guide has the case. Tests: `TestRefusedCodeLocationNamesWhoCanGrant` and `TestUnavailableConnectionNameIsNotDisclosed`.
- [x] 1.6 The reset path needs the action when the record names a connection, a repository or a branch, and needs no such action when it names none. Removal test: set `ConnectionFields` to nil in `NeedsReset` and `TestResetRefusesCustomCodeLocationWithoutTheUseAction` fails. Tests: `TestResetRefusesCustomCodeLocationWithoutTheUseAction`, `TestResetWithoutCustomCodeLocationNeedsNoUseAction`, `TestHandlerRefusesResetOfCustomCodeLocationWithoutTheUseAction`, `TestHandlerResetUsesTheServiceGuard` and `TestHandlerAllowsResetWithoutCustomCodeLocation`.

## 2. Decision

- [x] 2.1 The owner answered both questions on 31 December 2026: A for the repository rule and A for the branch change. The rule, the tests and the docs record the answers. Check: `make docs-lint` and `make openspec-validate`.
- [ ] 2.2 Archive the change after CI passes: `npx @fission-ai/openspec@1.15.0 archive repository-needs-connection-action --yes`.
