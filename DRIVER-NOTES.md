## Confirmed by the driver
- Operator instruction 3 (before implement): Operator note, round 2 of job-artifact-store-redaction (security code). The spec on main (od 7e2e448bb, #4564) answers the spec finding: the port is split in the recorder style. ReserveLogVersion (the version row, open and not current, and the key record, in one fenced transaction), then the adapter seals and writes the chunk blobs, then CommitLogVersion (confirm the chunk rows and move the current log to Earlier, in one fenced transaction). The refusal of the current version is an adapter case (history.ErrLatest from RedactItem); the service case is "an already replaced or redacted version". The design uses the real history.Redactor.Redact port. Read design.md and tasks.md again before you edit. The tree holds your work of round 1: keep what the spec still wants, change what the new spec changes. Do not tick any task except by the Check of its own text. Keep each guard with a test that fails when the guard is removed: run each removal, quote the failure in DRIVER-NOTES.md, and put the guard back. If a reviewer asks for a change outside these items, record it in DRIVER-NOTES.md as a follow-up and do not implement it. Never leave a removal mutation in the code. Security code: each layer (boundary, service, store, authorization) stops a hostile input alone, with its own test; a redundant check keeps a comment that says it is a defense-in-depth layer and names the layers it does not rely on. Never write a URL with user information (a name and a password before the host) in any file, test or commit, not even as an example: describe it in words and build test credentials with internal/fakecred. Run each PostgreSQL test in your shell; a skip is not a pass: if the policy refuses the command that sets the PostgreSQL URL, write the command in DRIVER-NOTES.md under "Actions for a person" and do not tick the task. No //nolint, no nosemgrep. Run one plain command in each call: no loops, no rtk, no sed -i. If a task text has a gap, stop with SPEC-FINDING.md. Keep the notes under 4000 bytes. Rules for this round (the previous turn lost its denied calls to them): read files with the Read tool, never with cat; edit files with the Edit tool, never with python3 or a heredoc; do not run `sqlc diff` (run `make generate`, and the gates check it); run only the go tests of the packages that you changed (for example ./pkg/job/... ./internal/store/jobstore/ ./internal/store/sqlite/ ./internal/store/postgres/), never a wide run such as ./pkg/backup/... ./pkg/store/... ./pkg/access/.... Operator note, round 2 of job-artifact-store-redaction (security code). The spec on main (od 7e2e448bb, #4564) answers the spec finding: the port is split in the recorder style. ReserveLogVersion (the version row, open and not current, and the key record, in one fenced transaction), then the adapter seals and writes the chunk blobs, then CommitLogVersion (confirm the chunk rows and move the current log to Earlier, in one fenced transaction). The refusal of the current version is an adapter case (history.ErrLatest from RedactItem); the service case is "an already replaced or redacted version". The design uses the real history.Redactor.Redact port. Read design.md and tasks.md again before you edit. The tree holds your work of round 1: keep what the spec still wants, change what the new spec changes. Do not tick any task except by the Check of its own text. Keep each guard with a test that fails when the guard is removed: run each removal, quote the failure in DRIVER-NOTES.md, and put the guard back. If a reviewer asks for a change outside these items, record it in DRIVER-NOTES.md as a follow-up and do not implement it. Never leave a removal mutation in the code. Security code: each layer (boundary, service, store, authorization) stops a hostile input alone, with its own test; a redundant check keeps a comment that says it is a defense-in-depth layer and names the layers it does not rely on. Never write a URL with user information (a name and a password before the host) in 
- Operator instruction 2 (before implement): Operator note, round 2 of job-artifact-store-redaction (security code). The spec on main (od 7e2e448bb, #4564) answers the spec finding: the port is split in the recorder style. ReserveLogVersion (the version row, open and not current, and the key record, in one fenced transaction), then the adapter seals and writes the chunk blobs, then CommitLogVersion (confirm the chunk rows and move the current log to Earlier, in one fenced transaction). The refusal of the current version is an adapter case (history.ErrLatest from RedactItem); the service case is "an already replaced or redacted version". The design uses the real history.Redactor.Redact port. Read design.md and tasks.md again before you edit. The tree holds your work of round 1: keep what the spec still wants, change what the new spec changes. Do not tick any task except by the Check of its own text. Keep each guard with a test that fails when the guard is removed: run each removal, quote the failure in DRIVER-NOTES.md, and put the guard back. If a reviewer asks for a change outside these items, record it in DRIVER-NOTES.md as a follow-up and do not implement it. Never leave a removal mutation in the code. Security code: each layer (boundary, service, store, authorization) stops a hostile input alone, with its own test; a redundant check keeps a comment that says it is a defense-in-depth layer and names the layers it does not rely on. Never write a URL with user information (a name and a password before the host) in any file, test or commit, not even as an example: describe it in words and build test credentials with internal/fakecred. Run each PostgreSQL test in your shell; a skip is not a pass: if the policy refuses the command that sets the PostgreSQL URL, write the command in DRIVER-NOTES.md under "Actions for a person" and do not tick the task. No //nolint, no nosemgrep. Run one plain command in each call: no loops, no rtk, no sed -i. If a task text has a gap, stop with SPEC-FINDING.md. Keep the notes under 4000 bytes. Operator note, round 2 of job-artifact-store-redaction (security code). The spec on main (od 7e2e448bb, #4564) answers the spec finding: the port is split in the recorder style. ReserveLogVersion (the version row, open and not current, and the key record, in one fenced transaction), then the adapter seals and writes the chunk blobs, then CommitLogVersion (confirm the chunk rows and move the current log to Earlier, in one fenced transaction). The refusal of the current version is an adapter case (history.ErrLatest from RedactItem); the service case is "an already replaced or redacted version". The design uses the real history.Redactor.Redact port. Read design.md and tasks.md again before you edit. The tree holds your work of round 1: keep what the spec still wants, change what the new spec changes. Do not tick any task except by the Check of its own text. Keep each guard with a test that fails when the guard is removed: run each removal, quote the failure in DRIVER-NOTES.md, and put the guard back. If a reviewer asks for a change outside these items, record it in DRIVER-NOTES.md as a follow-up and do not implement it. Never leave a removal mutation in the code. Security code: each layer (boundary, service, store, authorization) stops a hostile input alone, with its own test; a redundant check keeps a comment that says it is a defense-in-depth layer and names the layers it does not rely on. Never write a URL with user information (a name and a password before the host) in any file, test or commit, not even as an example: describe it in words and build test credentials with internal/fakecred. Run each PostgreSQL test in your shell; a skip is not a pass: if the policy refuses the command that sets the PostgreSQL URL, write the command in DRIVER-NOTES.md under "Actions for a person" and do not tick the task. No //nolint, no nosemgrep. Run one plain command in each call: no loops, no rtk, no sed -i. If a task text has a gap, stop with SPEC-FINDING.md. Keep th
- Ladder round 3: step 3, implementer claude sonnet, reviewer claude haiku (gates-continue-1: gates failed (scope: the change edits only files that its tasks or design name, go build, go vet (touched packages and their importers), golangci-lint (touched pack))
- Ladder round 2: step 2, implementer claude haiku, reviewer claude sonnet (gates: gates failed (golangci-lint (touched packages and their importers)))
- Operator instruction 1 (before implement): Operator note, first run of job-artifact-store-redaction (security code). Read design.md and tasks.md before you edit; write the failing tests of each group before the code, and quote their failure. Edit only the files that the tasks and the design name. Do not tick any task except by the Check of its own text. Keep each guard with a test that fails when the guard is removed: run each removal, quote the failure in DRIVER-NOTES.md, and put the guard back. If a reviewer asks for a change outside these items, record it in DRIVER-NOTES.md as a follow-up and do not implement it. Never leave a removal mutation in the code. Security code: each layer (boundary, service, store, authorization) stops a hostile input alone, with its own test; a redundant check keeps a comment that says it is a defense-in-depth layer and names the layers that it does not rely on. Never write a URL with user information (a name and a password before the host) in any file, test or commit, not even as an example: describe it in words and build test credentials with internal/fakecred. Run each PostgreSQL test in your shell; a skip is not a pass: if the policy refuses the command that sets the PostgreSQL URL, write the command in DRIVER-NOTES.md under "Actions for a person" and do not tick the task. No //nolint, no nosemgrep. Run one plain command in each call: no loops, no rtk, no sed -i. Keep the notes under 4000 bytes.

- Ladder round 1: step 1, implementer opencode opencode/big-pickle, reviewer claude haiku (start)

## Confirmed against the code
- 1.1: `npx @fission-ai/openspec@1.15.0 validate job-artifact-store-redaction` says the change is valid. The spec already held the words, so only the tick changed.
- 3.1: `StepRecord.Earlier` and `LogRef.Replaces` were on main but the body dropped them. `LogVersionOf` is new; `logOfRow` and `service_redact` call it; `encodeLog`, `decodeLog`, `encodePhase` and `decodePhase` keep both fields.
- 5.1: `ActionUnitRedact` was in the unclassified table. It is now `FamilyData`, with role tests.
- 5.2: The service already refused a principal without `unit:redact`. The new access test adds a custom role with only `job:read-logs`, plus viewer, planner, writer and maintainer; each is denied `unit:redact`.
- Commands: `go test -race ./pkg/access/ -run Redact` ok; `go test -race ./pkg/job/ -run 'TestLogVersionOf|TestServiceActionsRedact'` ok; `go test -race ./internal/store/jobstore/ -run 'TestBodyRoundTrip|TestLogOfRowFindsEarlierVersion'` ok.

## Removal mutations
- Remove `identity.ActionUnitRedact: FamilyData` from `pkg/access/access.go`, then `go test ./pkg/access/ -run 'TestEveryCoreActionIsClassifiedOrListed|TestUnitRedactRoles'`:
  `action "unit:redact" has no family and is not on the unclassified table` and `admin has unit:redact = false, want true`. The line is back.

## Differences from main
- Body JSON gains `replaces` on a log and `earlier` on a step record. Both are optional, so an older body still decodes.

## For the pull request description
- Add `unit:redact` to the data family; the admin role holds it, no other built-in role does.
- Keep the log version that a redaction replaced, so a retry finds it.

## Actions for a person
- Nothing yet.

## Follow-ups (not done in this round)
- Open at c7c9f52f5: 6.2 (e2e/job_log_redaction_test.go is missing), 6.4 (usability check), 6.5 (make check, archive). Parts: 2.1 (backup restore round-trip budget, see Gates), 4.2-4.4 and 5.2 (gaps in Removal runs), 6.3 (docs test not run by the agent). Gates failed: see Gates.

## Removal runs (operator, c7c9f52f5; each guard removed, the narrow test run, the file restored by name; git diff --stat empty after each)
REMOVAL RUNS, job-artifact-store-redaction (guard removed with `if false && ...` or early return, narrow test, git checkout after each)
Format: file:line | guard | test | result | detail

pkg/job/artifactstore.go
:64 | Records nil refused | NeedsItsPorts | PASSES | NewArtifactReader (artifactreader.go:53) refuses the same nil; layers cover each other
:66 | Redactions nil refused | NeedsItsPorts | FAILS | subtest no_redaction_store
:68 | Jobs nil refused | NeedsItsPorts | FAILS | subtest no_job_store
:70,72,74 | Blobs/Sealer/Namespaces nil (all three removed together) | NeedsItsPorts | PASSES | NewArtifactReader refuses each too
:100 | resolve: fence.Namespace != ns | all TestArtifactStore* | PASSES | line :109 catches it; test fence has same namespace name, so :100 is never reached alone
:109 | resolve: n.Name != ns or fence != current | HostileAdapterRefusesBeforeAnyWrite | FAILS | a_fence_of_an_old_owner
:127 | logRecord: rec.Unit.Namespace() != ns | HostileAdapterRefusesBeforeAnyWrite | FAILS | a_version_row_of_another_namespace
:135 | logRecord: job ID segment check | HostileAdapterRefusesBeforeAnyWrite | FAILS | a_job_ID_with_a_dot_dot_in_the_blob_key
:157 | ReplaceLog: Body == nil | HostileAdapterRefusesBeforeAnyWrite | FAILS | no_body (nil pointer panic)
:157 | ReplaceLog: From not a version ID | HostileVersionIDRefusedBeforeAnyRead + Hostile...BeforeAnyWrite | FAILS | a_version_ID_with_a_dot_dot; "1 record reads, want no read"
:185 | retry rule reserved.ID != next | RetryRedactsTheOlderVersion | FAILS | retry of ReplaceLog = seal log chunk 0: secret key not found
:210 | writeChunks error stops commit | CrashAfterReserveLeavesNoCurrentVersion | FAILS | ReplaceLog with a failed blob write = nil
:346 | Redact: item namespace != fence namespace | all TestArtifactStore* | PASSES | GAP: no test sends a record of another namespace than the fence (resolve and store cover it)
:350 | Redact: resolve error returned | HostileAdapterRefusesBeforeAnyWrite | FAILS | a_fence_of_an_old_owner
:361 | Redact: refuse kind that is not plan or log | all TestArtifactStore* | PASSES | GAP: no test sends another item kind to the adapter
:399 | checkLogItem: CheckLogRedaction (ErrLatest) | HostileCurrentVersionIsErrLatest | FAILS | want ErrLatest and no call
:422 | checkPlanItem: CheckPlanRedaction | HostilePlanOfRunningJob | FAILS | want ErrInProgress and no call
:439 | jobOfItem: unit != r.Item.Unit | HostileAdapterRefusesBeforeAnyWrite | FAILS | a_version_row_of_another_namespace
:448 | jobOfItem: historyUnit(&j) != r.Item.Unit | all TestArtifactStore* | PASSES | GAP: no test gives a job of another unit

pkg/job/service_redact.go
:62 | LogVersionOf nil -> ErrNotFound | TestRedactHostileServiceRefusesBeforeAnyBlobRead | FAILS | a_version_of_another_job_of_the_namespace (nil pointer panic)
:68 | CheckLogRedaction error returned | same | FAILS | a_version_of_a_step_that_still_runs (only that row; the redacted rows are caught by :73)
:73 | old.RedactedAt non-zero -> ErrRedacted | same | FAILS | a_version_that_is_redacted_already, a_replaced_version_that_is_redacted_already
(rows "another namespace" and "another job" both reach :62 only; not separate guards)

internal/api/jobs/redact.go
:167 | match == "" | TestHostileRedactEmptyMatchIsRefused | FAILS | one_empty_match, empty_match_after_a_valid_one (status 200)
:167 | len(match) > MaxSubstitutionBytes | TestHostileRedactMatchOverTheSizeLimitIsRefused | FAILS | both subtests (status 200)
:155 | validLogVersionID not true -> refuse (whole call) | TestHostileRedactVersionThatIsNotAnIDIsRefused | FAILS | all 8 versions answer 200
:130 | validLogVersionID len(v) > maxVersionID | TestHostileRedact* | PASSES | GAP: no "jlv-" + over 64 bytes case ("long version" row in confirm_redact_test.go uses "vvv..." and fails the prefix instead)
(handler layer only; the service is a fake in these tests, so the service layer is not in the path)

internal/store/jobstore (tests use a fake runner: failover-version check and rollback are done by the test double hostileRunner, not by store code)
redactionrow.go:66 | CheckNewRedaction: fence ns != item ns | OldHolderFence + PlanOldHolderFence | FAILS | another_namespace (answers audit-entry error instead of ErrFenced); fence versions are tested only through the fake runner
tx.go:794 | checkRedactItem: entry namespace != fence namespace | TestHostileRedact* | PASSES | covered by redactionrow.go:66; no test sends only the entry mismatch
tx.go:784 | checkRedactItem: kind not plan or log | TestHostileRedact* | PASSES | GAP: no test of another kind
tx.go:790 | checkRedactItem: e.Validate() error | TestHostileRedact* | PASSES | GAP: "an invalid audit entry" row only checks that no text leaks, not the refusal
tx.go:833 | redactItem: existing record -> ErrRedacted | TestHostileRedact* | PASSES | GAP: the fake InsertRedaction answers ErrRedacted too; second call only checked for text
tx.go:837 | target.rule() error returned | CurrentVersion, PlanJobNotEnded | FAILS | want history.ErrLatest; want history.ErrInProgress
tx.go:854 | AppendAuditEntry error returned (audit-failure rollback) | ItemAuditInsertFails, PlanAuditInsertFails | FAILS | RedactItem ... failed audit append = nil
tx.go:884 | redactedKeyRef: keyRef namespace != fence namespace | TestHostileRedact* | PASSES | GAP (covered by the earlier checks)
tx.go:895 | key.ID != r.ItemKey or t.itemKey != r.ItemKey | TestHostileRedact* | PASSES | GAP: "a record of another item key" rows check only no text, not the refusal
tx.go:969 | planTargetOf: jobHistoryUnit != item unit | TestHostileRedactPlanOfAnotherOwner | FAILS | another_unit_of_the_namespace, another_tool
tx.go:979 | planTargetOf: len(body.Parts) == 0 (reserve) | TestHostileRedactPlanReserve | FAILS | RedactItem of a reserved plan = nil
tx.go:1056 | logVersionOfItem: jobHistoryUnit != item unit | TestHostileRedact* | PASSES | GAP: no store test of a log version of another unit
tx.go (rule closure of logTargetOf) | mutation: error copies version SHA256 (no-text rule) | TestHostileRedactItemHoldsNoMatchText | FAILS | the_current_version
tx.go (mark closure of logTargetOf) | mutation: audit entry Reason copies version text | TestHostileRedactItemHoldsNoMatchText | FAILS | a_redaction
tx.go (rule closure of planTargetOf) | mutation: error copies plan StateVersion | TestHostileRedactPlanHoldsNoMatchText | FAILS | a_job_that_has_not_ended
tx.go (mark closure of planTargetOf) | mutation: audit entry Reason copies plan text | TestHostileRedactPlanHoldsNoMatchText | FAILS | a_redaction
(TestHostileRedactItemControl, TestHostileRedactPlanControl are controls with no guard; not mutated)

pkg/access/access.go:220 | families line ActionUnitRedact removed | TestRedactAuthorizationDenied, TestUnitRedactRoles | TestUnitRedactRoles FAILS (admin has unit:redact = false); TestRedactAuthorizationDenied PASSES (a deny test cannot fail when an action loses its family)

Q1 (task 4.1 retry case): TestArtifactStoreRetryRedactsTheOlderVersion, pkg/job/artifactstore_test.go:559 (first Redact fails once at :574, retry ReplaceLog at :590, retry Redact at :602, older version ErrShredded at :606-608 and raw chunk at :624-626). It is a fake-store test. internal/store/sqlite/redactor_test.go:48 and internal/store/postgres/redactor_test.go:49 hold only TestArtifactStoreRedactorConformance (historytest.RunRedactor with the situations); they have no retry case. So the retry case is not run against the real SQL adapters.

Q2 (task 5.2): Route case: TestJobActionRoutesRedactChecksTheActions, internal/api/jobs/confirm_redact_test.go:456 (caller that reads the job but cannot redact gets 403 and no service call; caller that cannot read gets 404). It uses fake grant strings, not the roles writer/viewer or a job:read-logs-only principal. Authorizer case: TestRedactAuthorizationDenied, pkg/access/access_test.go:806 (viewer, planner, writer, maintainer and a logreader role with only job:read-logs are denied unit:redact), and TestUnitRedactRoles :776. Service case: pkg/job/service_redact_test.go:394 ("read but no redact action" -> identity.ErrDenied) and :396; they use a fake authorizer, no roles. Missing: no single test sends writer, viewer and job:read-logs-only principals through the route AND through the service; and the families-line removal makes only the positive admin test (TestUnitRedactRoles) fail, not TestRedactAuthorizationDenied.

Final: git status --short -> "?? DRIVER-NOTES.md" only; git diff --stat -> empty. GOCACHE /var/tmp/gocache-agent1 removed; /var/tmp free 9.6 GB.

## Gates (operator, c7c9f52f5; nothing was fixed)
- make generate rc 0, no tracked file changed (it makes the ignored clients/typescript/src). sqlc diff rc 0, clean. (`make sqlc` is not a target of the Makefile.)
- make test-changed rc 2: "golangci-lint, golangci-lint of the journal build, nilaway, go test".
  - golangci-lint: 30 issues (cyclop 3, dupword 2, exhaustive 3, exhaustruct_v5 2, funcorder 6, gci 1, gocognit 3, gocritic 1, gofumpt 1, golines 2, nestif 1, revive 2, staticcheck 1), in pkg/job/artifactstore.go, pkg/job/artifactstore_test.go, pkg/dustpan/jobservice.go, internal/store/{sqlite,postgres}/redactor_test.go and others.
  - nilaway: 1 finding, pkg/job/artifactstore_test.go:613:70.
  - go test: TestRoundTripsOfBackup (restore of 3 stacks and 3 workspaces: 1740 round trips, want 1744: the new tables change the restore round trips; internal/servertest/roundtrips_test.go is no file of any task), TestRoundTripsOfRestoreWithSwapConflict; TestServeKeyFileStartsOnEmptyStore/postgres ("server did not start in time"), TestBulkLockLatency/postgres (p95 5.4 s above 3 s): both load-sensitive.
- make docs-lint rc 2 with the ignored clients/typescript/src present (adr-decisions: .repowise/decisions.yaml is not the output of the ADRs); rc 0 without that directory (0 hard violations). It is an artifact of make generate, not of the change.

## Round 4 work list (operator, from c7c9f52f5; read this section first; no work that no task names)
Only these items, by task. Do not tick a task except by the Check of its own text.
1. Lint (the 31 lines below, from make test-changed; fix the code, never the lint config; no //nolint). Small functions: split the long test functions and the cyclop/gocognit functions (pkg/job/artifactstore.go writeChunks, pkg/dustpan/jobservice.go newJobService); order the methods of ArtifactStores (exported first) for funcorder; run gofumpt/golines/gci on the files.
2. Nilaway: pkg/job/artifactstore_test.go:613:70 (a possible nil dereference of a value that the test also checks); fix the code so nilaway sees the check.
3. Gap list: the section "Removal runs" above lists each guard whose removal passes (GAP). For each GAP guard in artifactstore.go :346 :361 :448, internal/api/jobs/redact.go:130, jobstore tx.go :784 :790 :833 :884 :895 :1056: add a case that fails when the guard is removed, send to that layer alone; run the removal, quote the failure here, put the guard back. Guards that a second layer covers (artifactstore.go :64 :70-:74, :100, tx.go:794) keep their comments; add no case.
4. Task 4.1: the retry case (the Redact step fails once after the new version exists; the retry redacts the older version) on the real SQL adapters, in internal/store/sqlite/redactor_test.go and internal/store/postgres/redactor_test.go. pkg/job/artifactstore_test.go:559 runs it on a fake store only.
5. Task 5.2: one test that takes a writer, a viewer and a principal with job:read-logs only through the route AND the service and is denied unit:redact in both. Check that it fails when the ActionUnitRedact line of families is removed (today TestUnitRedactRoles does, TestRedactAuthorizationDenied does not).
6. Task 6.2: the new file e2e/job_log_redaction_test.go (the e2e step of the task text).
7. Task 2.1: the spec adds internal/servertest/roundtrips_test.go to the files of task 2.1: set the budgets of the restore flows to the measured numbers (restore of 3 stacks and 3 workspaces: 1740 round trips, want 1744 at c7c9f52f5; run TestRoundTripsOfBackup and TestRoundTripsOfRestoreWithSwapConflict with PostgreSQL and use the numbers that the test prints).
8. Task 6.3: run TestDocsJobsRedactSectionNamesRealRoutes (e2e/docs_commands_test.go) and make docs-lint.
If TestServeKeyFileStartsOnEmptyStore or TestBulkLockLatency fail in a gate, run each alone once and record the result; do not change them.

### Lint and nilaway findings of c7c9f52f5
- e2e/docs_commands_test.go:323:54: filepathJoin: "docs/guides/jobs.md" contains a path separator (gocritic)
- internal/store/postgres/redactor_test.go:192:2: missing cases in expression switch: historytest.SituationLatest, historytest.SituationReplayBase, historytest.SituationUpdateActive, historytest.SituationBlamePending, historytest.Si
- internal/store/sqlite/redactor_test.go:186:2: missing cases in expression switch: historytest.SituationLatest, historytest.SituationReplayBase, historytest.SituationUpdateActive, historytest.SituationBlamePending, historytest.Situ
- pkg/dustpan/jobservice.go:37:1: calculated cyclomatic complexity for function newJobService is 13, max is 12 (cyclop)
- pkg/dustpan/jobservice_artifacts_internal_test.go:62:20: flag-parameter: parameter 'withBlobs' seems to be a control flag, avoid control coupling (revive)
- pkg/job/artifactstore.go:121:1: unexported method "logRecord" for struct "ArtifactStores" should be placed after the exported method "Redact" (funcorder)
- pkg/job/artifactstore.go:208:1: unexported method "writeAndCommit" for struct "ArtifactStores" should be placed after the exported method "Redact" (funcorder)
- pkg/job/artifactstore.go:243:1: cognitive complexity 16 of func `(*ArtifactStores).writeChunks` is high (> 15) (gocognit)
- pkg/job/artifactstore.go:243:1: function-result-limit: maximum number of return results per function exceeded; max 3 but got 5 (revive)
- pkg/job/artifactstore.go:243:1: unexported method "writeChunks" for struct "ArtifactStores" should be placed after the exported method "Redact" (funcorder)
- pkg/job/artifactstore.go:257:1: `if n > 0` has complex nested blocks (complexity: 4) (nestif)
- pkg/job/artifactstore.go:285:1: unexported method "putChunk" for struct "ArtifactStores" should be placed after the exported method "Redact" (funcorder)
- pkg/job/artifactstore.go:318:1: unexported method "deleteChunks" for struct "ArtifactStores" should be placed after the exported method "Redact" (funcorder)
- pkg/job/artifactstore.go:355:2: missing cases in expression switch: secret.ItemKindState (exhaustive)
- pkg/job/artifactstore.go:99:1: File is not properly formatted (golines)
- pkg/job/artifactstore.go:99:1: unexported method "resolve" for struct "ArtifactStores" should be placed after the exported method "Redact" (funcorder)
- pkg/job/artifactstore_test.go:281:22: QF1008: could remove embedded field "MemorySealer" from selector (staticcheck)
- pkg/job/artifactstore_test.go:336:30: newArtRig - text always receives artSecret ("token=hunter2") (unparam)
- pkg/job/artifactstore_test.go:367:8: job_test.artRig is missing fields store, art (exhaustruct_v5)
- pkg/job/artifactstore_test.go:376:1: File is not properly formatted (gci)
- pkg/job/artifactstore_test.go:376:1: File is not properly formatted (gofumpt)
- pkg/job/artifactstore_test.go:381:9: job.Job is missing fields ID, NamespaceID, Spec, State, Wait, Reason, Phases, Current, StartedBy, Source, Agent, AgentMode, BreakGlass, Trigger, Delivery, Closed, Verification, IdempotencyKey, 
- pkg/job/artifactstore_test.go:463:91: (*artRig).redaction - result 1 (opendustpan.org/opendustpan/pkg/audit.Entry) is always nil (unparam)
- pkg/job/artifactstore_test.go:489:1: calculated cyclomatic complexity for function TestArtifactStoreReplaceLogSealsEachChunk is 17, max is 12 (cyclop)
- pkg/job/artifactstore_test.go:559:1: calculated cyclomatic complexity for function TestArtifactStoreRetryRedactsTheOlderVersion is 19, max is 12 (cyclop)
- pkg/job/artifactstore_test.go:559:1: cognitive complexity 16 of func `TestArtifactStoreRetryRedactsTheOlderVersion` is high (> 15) (gocognit)
- pkg/job/artifactstore_test.go:613:70: [31merror: [0mPotential nil panic detected. Observed nil flow from source to dereference point: 
- pkg/job/artifactstore_test.go:676:1: cognitive complexity 18 of func `TestArtifactStoreHostileAdapterRefusesBeforeAnyWrite` is high (> 15) (gocognit)
- pkg/job/artifactstore_test.go:721:13: Duplicate words (dot) found (dupword)
- pkg/job/artifactstore_test.go:729:13: Duplicate words (dot) found (dupword)
- pkg/job/artifactstore_test.go:94:1: File is not properly formatted (golines)
