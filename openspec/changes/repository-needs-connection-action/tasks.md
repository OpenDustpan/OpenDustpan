## 1. Build

- [x] 1.1 The rule in `NeedsOf` and `NeedsKeyed`. Removal test: `TestNeedsOf`, `TestNeedsOfARepositoryWithNoConnection` and, for the replay, `TestKeyedReplayAfterALostActionIsRefused`. Denial entry test: `TestPutOfARepositoryNeedsTheUseAction`.
- [x] 1.2 A write that keeps the repository needs no action. Test: `TestPutThatKeepsTheRepositoryNeedsNoUseAction`.
- [x] 1.3 The reference page. Check: `make docs-lint`.
- [x] 1.4 An end-to-end step in `e2e/unit_settings_test.go`: a caller with only `unit:manage` gets 403 for another repository.
