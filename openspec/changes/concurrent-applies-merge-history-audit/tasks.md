## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [x] 1.1 Check parent and claim IDs in TestHistoryShowsClaimPerMergedVersion in internal/api/inventory/units_at_test.go and the SQLite upload test in internal/api/tfe/claim_merge_adapter_test.go. The inventory change log alone has no version ID.
- [x] 1.2 Check the filter in TestMergedAuditEntry in internal/api/audit/audit_test.go and the transaction rollback in checkRefusedMerge. A missing audit time must leave the version pending.

- [x] 1.3 Check both merged values in TestClaimMergeAdapter_MergesAndRefusesReplay in internal/api/tfe/claim_merge_adapter_test.go. Use the real store and reader to check sealed bytes and masked resource reads. The unsealed finalize check failed before the store guard.

- [x] 1.4 SECURITY. Verify 403 in TestMergedHistoryDeniesWithoutUnitRead and TestMergedAuditRequiresNamespaceReadAudit at the inventory and audit handlers.
- [x] 1.5 SECURITY. Add the conformance suite of inventory.VersionReader in NEW file pkg/store/storetest/version_history.go (`RunVersionHistory`) and run it from both SQL adapters: the fields of each record, no pending version, the namespace containment, the at bound, the order and the limit of 100. Add the cases of the sealed guard, of a merge record with no time and of a version row that already holds a claim to `RunClaimFinalize`, so that both adapters run them. Check: `go test -run 'TestVersionHistoryConformance|TestClaimFinalizeConformance' ./internal/store/sqlite/ ./internal/store/postgres/` passes, and fails when the namespace condition of the history query, the sealed guard or the row count check is removed.
- [x] 1.6 SECURITY. Add the hostile tables TestClaimIDQueryHostile in internal/api/audit/audit_test.go and TestHistoryQueryHostile in internal/api/inventory/units_at_test.go: a repeated value, 129 characters, `%00`, `../x`, an empty value and `history` without `at`. Each expects 400 `request.invalid-query`. Check: each table fails when its boundary check is removed.

## 2. Build

- [x] 2.1 Store parent pointer, base ID (the state version that the plan of the apply claim used) and claim ID in the baseline in name order and expose them in the tool-neutral inventory history. Edit the baseline, queries, backups and workspace commits in internal/store/sqlite and internal/store/postgres. Add inventory version reads to pkg/inventory and internal/api/inventory. Edit the route declaration and the adapter for `GET /api/dustpan/v1/namespaces/{namespace}/units?at={time}&history={unitID}` in the files that main declares for it. Check: `GET /api/dustpan/v1/namespaces/{namespace}/units?at={time}&history={unitID}` shows parent and claim per version with declared read action.
- [x] 2.2 Build the entry through MergeRecord.Entry in the shared store codec and write the merged audit entry in the same fenced transaction. Edit the route declaration and the adapter in internal/api/audit for `GET /api/audit/entries` in the files that main declares for it. Check: `GET /api/audit/entries` shows the merged entry with declared read action and no plain secrets.

## 3. Definition of done

- [x] 3.1 TestClaimMergeHistoryOpenTofu runs two real OpenTofu applies in separate local directories. Each job downloads the same accepted claim base. A loopback fixture holds both terraform_data create provisioners until it records both starts. Check both ends, both disjoint changes and the unchanged base resource by ID. Publish under each job lock and check both accepted claim IDs, jobs, parents and bases in history and audit with an access token on SQLite and PostgreSQL.
- [x] 3.2 Write the docs page for merge history and audit in NEW file docs/guides/merge-history-and-audit.md. Check: Docs page for merge history renders and each command runs as written. Confirmed by: CI (an e2e step in the NEW file e2e/concurrent_applies_merge_history_audit_docs_test.go runs each command of the docs page against the e2e test server). `make docs-lint` passes on each edited guide.
- [ ] 3.3 Agent pre-run (human run-through in person-steps (concurrent-applies-merge-history-audit 3.3)): Run usability check of the history and audit path via `GET /api/dustpan/v1/namespaces/{namespace}/units?at={time}&history={unitID}` and `GET /api/audit/entries` with an access token. Check: Developer completes history check from the docs page alone. Record the transcript in the pull request body.
- [ ] 3.4 Run wiring, route, e2e, docs, and usability checks with make check, covering `GET /api/dustpan/v1/namespaces/{namespace}/units?at={time}&history={unitID}` and `GET /api/audit/entries` with an access token. Check: make check passes with zero findings. Confirmed by: CI (the agent runs the fast checks only).

- [x] 3.5 TestClaimMergeHistory registers two claims with job tokens, uses capability-only uploads, checks both final resources and runs the guide requests with an access token. This checks the server contract separately from the provider overlap in 3.1.

- [x] 3.6 TestClaimMergeHistory checks workspace discovery by name and ID and the current state endpoint after the first commit. A job with an accepted claim sees its base. An access token sees the latest version. Check the version, job, claim, parent and base of the merge entries against history on SQLite and PostgreSQL.

- [ ] 3.7 Verify two direct OpenTofu remote applies with overlapping provider operations and unmodified client serials. The fixture in 3.1 overlaps local create provisioners. It serializes the locked TFE-compatible uploads and advances the second serial because the declaration checks the current version before the merge. Check the same resource IDs, history and audit on both stores without an override.
