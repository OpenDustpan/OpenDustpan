## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [ ] 1.1 Add failing history test for parent pointer and claim ID on merged versions in pkg/inventory/inventorytest/mem_test.go (func TestHistoryConformance is there). TestHistoryShowsClaimPerMergedVersion is NEW. Check: TestHistoryShowsClaimPerMergedVersion fails on main.
- [ ] 1.2 Add failing audit test for one entry per version with its claim, parent, base and job IDs in the same transaction in NEW file pkg/audit/merge_record_test.go. TestMergedAuditEntry is NEW. Check: TestMergedAuditEntry fails on main.
- [ ] 1.3 Add failing sealed values test for merges from two parents with masked reads and unsealed refusal in NEW file pkg/audit/merge_sealed_test.go. TestMergeKeepsSealedValues is NEW. Check: TestMergeKeepsSealedValues fails on main.

- [ ] 1.4 SECURITY. Add a hostile handler test for the HTTP handler authorization layer in NEW file pkg/audit/merge_handler_authz_test.go. The test reads the state version list and the merged audit entry without the read actions and expects 403 for each. TestMergedHistoryAndAuditDenyWithoutReadAction is NEW. Check: TestMergedHistoryAndAuditDenyWithoutReadAction fails on main.

## 2. Build

- [ ] 2.1 Store parent pointer, base ID (the state version that the plan of the apply claim used) and claim ID in the baseline in name order and expose them in the tool-neutral inventory history. Edit the baseline, queries, backups and workspace commits in internal/store/sqlite and internal/store/postgres. Add inventory version reads to pkg/inventory and internal/api/inventory. Edit the route declaration and the adapter for `GET /api/dustpan/v1/namespaces/{namespace}/units?at={time}&history={unitID}` in the files that main declares for it. Check: `GET /api/dustpan/v1/namespaces/{namespace}/units?at={time}&history={unitID}` shows parent and claim per version with declared read action.
- [ ] 2.2 Build mergeRecord through newMergeRecord (NEW) in the shared store codec and write the merged audit entry in the same fenced transaction. Edit the route declaration and the adapter in internal/api/audit for `GET /api/audit/entries` in the files that main declares for it. Check: `GET /api/audit/entries` shows the merged entry with declared read action and no plain secrets.

## 3. Definition of done

- [ ] 3.1 Add e2e step in NEW file e2e/concurrent_applies_merge_history_audit_test.go with fake cloud provider log for two concurrent applies and history check via `GET /api/dustpan/v1/namespaces/{namespace}/units?at={time}&history={unitID}` with an access token. Check: make e2e with real OpenTofu shows overlapping provider periods, final state with both changes, two versions with claims, and no lost resource.
- [ ] 3.2 Write the docs page for merge history and audit in NEW file docs/guides/merge-history-and-audit.md. Check: Docs page for merge history renders and each command runs as written. Confirmed by: CI (an e2e step in the NEW file e2e/concurrent_applies_merge_history_audit_docs_test.go runs each command of the docs page against the e2e test server). `make docs-lint` passes on each edited guide.
- [ ] 3.3 Agent pre-run (human run-through in person-steps (concurrent-applies-merge-history-audit 3.3)): Run usability check of the history and audit path via `GET /api/dustpan/v1/namespaces/{namespace}/units?at={time}&history={unitID}` and `GET /api/audit/entries` with an access token. Check: Developer completes history check from the docs page alone. Record the transcript in the pull request body.
- [ ] 3.4 Run wiring, route, e2e, docs, and usability checks with make check, covering `GET /api/dustpan/v1/namespaces/{namespace}/units?at={time}&history={unitID}` and `GET /api/audit/entries` with an access token. Check: make check passes with zero findings. Confirmed by: CI (the agent runs the fast checks only).
