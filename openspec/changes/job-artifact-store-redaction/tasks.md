## 1. Spec words (depends on the archive of add-job-service-routes-start-1)

- [x] 1.1 Edit `openspec/changes/job-artifact-store-redaction/specs/job-actions/spec.md` as written: `job:cancel`, `job:approve`, the start action for a confirmation, `unit:redact`, `job.not-found`. Spec text only.
  - Check: `npx @fission-ai/openspec@1.15.0 validate job-artifact-store-redaction`

## 2. The SQL redaction log (can land first as its own pull request)

- [x] 2.1 Add the tables `redactions` and `redaction_targets` to the baseline of both dialects, in name order, and the queries in `internal/store/sqlite/queries.sql` and `internal/store/postgres/queries.sql`, then run `make generate`. NEW tables, so this task names the registry files `pkg/backup/backup.go` and `pkg/backup/portable_tables.go` and puts both tables on the portable list. The new tables add restore round trips, so raise the round-trip budgets of the backup and restore flows in `internal/servertest/roundtrips_test.go` by the count that the tables add. The test gives the count. No route: the test counts the database round trips of the backup and the restore flows only.
  - Check: `go test -race ./pkg/backup/... ./pkg/store/...`, `go test -race ./internal/servertest/ -run "TestRoundTripsOfBackup|TestRoundTripsOfRestoreWithSwapConflict"` and `sqlc diff`
  - Confirmed by: CI
  - OpenDustpan: `internal/store/sqlite/migrations/`, `internal/store/postgres/migrations/`, `internal/store/sqlite/queries.sql`, `internal/store/postgres/queries.sql`, `pkg/backup/backup.go`, `pkg/backup/portable_tables.go`, `internal/servertest/roundtrips_test.go`
- [x] 2.2 SECURITY. Implement `history.RedactionLog` (`pkg/history/redaction.go:195`) in both store adapters (`internal/store/sqlite/`, `internal/store/postgres/`) and run `historytest.RunRedactions` (`internal/history/historytest/redactions.go:25`) against SQLite and PostgreSQL in the NEW test files `internal/store/sqlite/redactions_test.go` and `internal/store/postgres/redactions_test.go`, as `internal/store/postgres/jobs_test.go` does for the job stores.
  - Check: `go test -race ./internal/store/sqlite/ ./internal/store/postgres/ -run Redact -timeout 60m`
  - Confirmed by: CI
  - OpenDustpan: `internal/store/jobstore/`, `internal/store/sqlite/`, `internal/store/postgres/`, `internal/store/sqlite/redactions_test.go`, `internal/store/postgres/redactions_test.go`

## 3. The job record and the store port

- [x] 3.1 The fields `StepRecord.Earlier` (`pkg/job/step.go:110`) and `LogRef.Replaces` are on main. Add the NEW function `LogVersionOf` in `pkg/job/step.go`. Make `logOfRow` (`internal/store/jobstore/record.go:747`) and `pkg/job/service_redact.go` call `LogVersionOf`. Make the store keep the two fields: `logBody` has no `Replaces` and `encodeLog` and `decodeLog` in `internal/store/jobstore/body.go` write the zero value, and `stepBody` does not carry `Earlier`, so `decodeLog` and `decodePhase` must decode the stored values and the encoders must write them. Without this, a stored step record loses its older versions and a retry cannot find them.
  - Check: table test `TestLogVersionOf` (fails on main: no such function), the unit test that a retry finds the older version, and a round-trip test in `internal/store/jobstore/body_test.go` that a step record with `Earlier` and `Replaces` set comes back from `decodePhase` with both values (fails on main: `decodeLog` returns an empty `Replaces` and `decodePhase` returns a nil `Earlier`).
  - Confirmed by: CI
  - OpenDustpan: `pkg/job/step.go`, `pkg/job/service_redact.go`, `internal/store/jobstore/record.go`, `internal/store/jobstore/body.go`, `internal/store/jobstore/body_test.go`
- [x] 3.2 SECURITY. Add the NEW port `RedactionStore` with the NEW methods `ReserveLogVersion`, `CommitLogVersion` and `RedactItem` in the NEW file `pkg/job/redactionstore.go`, with the conformance cases in `pkg/job/jobtest` first, then both SQL adapters. `ReserveLogVersion` writes the version row (open, not current) and the key record in one fenced transaction. `CommitLogVersion` confirms the chunk rows and moves the current log to `Earlier` in one fenced transaction. Conformance cases for the two methods include: a reserved version that is never committed is not current and does not change the current log. Run the `RedactionStore` conformance in the NEW test files `internal/store/sqlite/redactionstore_test.go` and `internal/store/postgres/redactionstore_test.go`.
  - Check: `go test -race ./pkg/job/... -timeout 60m` and `go test -race ./internal/store/sqlite/ ./internal/store/postgres/ -run Redact -timeout 60m`
  - Confirmed by: CI
  - OpenDustpan: `pkg/job/redactionstore.go`, `pkg/job/jobtest/`, `internal/store/jobstore/tx.go`, `internal/store/sqlite/redactionstore_test.go`, `internal/store/postgres/redactionstore_test.go`

## 4. The adapter

- [x] 4.1 SECURITY. Write the NEW constructor `job.NewArtifactStore` and `ReplaceLog` in the NEW file `pkg/job/artifactstore.go`, in the recorder order: `ReserveLogVersion`, then the sealed chunk blobs, then `CommitLogVersion`. Run `historytest.RunRedactor` with `JobArtifactSituations` and `JobLogSituations` against the real SQL adapters in the NEW test files `internal/store/sqlite/redactor_test.go` and `internal/store/postgres/redactor_test.go` (the package `pkg/job` cannot import `internal/store`). `ReplaceLog` must also finish a retry: when the older version already has a next version, the retry skips the `From` check that answers `ErrConflict` and only redacts the older version. Test: the `Redact` step fails once after the new version exists; the retry redacts the older version, and the older version no longer holds the secret.
  - Check: `go test -race ./pkg/job/... -timeout 60m` and `go test -race ./internal/store/sqlite/ ./internal/store/postgres/ -run Redact -timeout 60m`
  - Confirmed by: CI
  - OpenDustpan: `pkg/job/artifactstore.go`, `internal/history/historytest/`, `internal/store/sqlite/redactor_test.go`, `internal/store/postgres/redactor_test.go`
- [x] 4.2 SECURITY. Add the hostile table for each layer of the design, in the NEW file `pkg/job/artifactstore_test.go`, each case with a test that fails when its guard is removed. A check that looks redundant keeps a comment that says it is a defense-in-depth layer and names the other layers it does not rely on.
  - Check: `go test -race ./pkg/job/...`
  - Confirmed by: CI
  - OpenDustpan: `pkg/job/artifactstore_test.go`
- [x] 4.3 SECURITY. Add the hostile tests of the boundary layer and the service layer, each sent to that layer alone: in NEW file `internal/api/jobs/redact_hostile_test.go` an empty match, a match over the size limit and a version ID that is not an ID, each answers 400 with no state change; in NEW file `pkg/job/redact_hostile_test.go` a version of another job, a version of another namespace, a running step and an already replaced or redacted version, each refused before any blob read. The refusal of the current version with `history.ErrLatest` is an adapter case: add it to the adapter tests of task 4.2, sent to `RedactItem`. Each case has a test that fails when its guard is removed.
  - Check: `go test -race ./internal/api/jobs/... ./pkg/job/... -run Hostile`
  - Confirmed by: CI
  - OpenDustpan: `internal/api/jobs/redact_hostile_test.go`, `pkg/job/redact_hostile_test.go`
- [x] 4.4 SECURITY. Add the hostile tests of the store layer in NEW file `internal/store/jobstore/redact_hostile_test.go`: a failed audit insert in the middle of `RedactItem` leaves no row changed, a fence of an old holder answers `namespace.ErrFenced` (`pkg/namespace/namespace.go:39`) with nothing written, and a test reads every audit field, the record JSON and the error text for the match text and finds none. Each case has a test that fails when its guard is removed.
  - Check: `go test -race ./internal/store/jobstore/... -run Hostile -timeout 60m`
  - Confirmed by: CI
  - OpenDustpan: `internal/store/jobstore/redact_hostile_test.go`

## 5. The action family

- [x] 5.1 SECURITY. Add `identity.ActionUnitRedact: FamilyData` to `families`. This task edits `pkg/identity/identity.go` only if the action list needs it, and it names `pkg/access/access.go` as the registry file. Change `pkg/access/access_test.go`: take `ActionUnitRedact` out of the "no family" list, and add role tests (`admin` holds it, `viewer`, `writer`, `maintainer`, `planner` do not).
  - Check: `go test -race ./pkg/access/...`
  - Confirmed by: CI
  - OpenDustpan: `pkg/access/access.go`, `pkg/access/access_test.go`, `pkg/identity/identity.go`
- [x] 5.2 SECURITY. Add the hostile test of the authorization layer in `pkg/access/access_test.go`: a `writer`, a `viewer` and a principal with `job:read-logs` only are denied `unit:redact` at the route and again in the service; the test fails when the `ActionUnitRedact` line of `families` is removed.
  - Check: `go test -race ./pkg/access/... ./pkg/job/... -run Redact`
  - Confirmed by: CI
  - OpenDustpan: `pkg/access/access_test.go`

## 6. Wiring, e2e and docs

- [x] 6.1 SECURITY. Replace `Artifacts: nil` in `pkg/dustpan/jobservice.go` with the adapter, built as `newJobArtifactReader` builds its reader. With a missing port the route stays `job.unsupported`.
  - Check: wiring test that the route answers 200 with the store and 422 `job.unsupported` without a blob store
  - Confirmed by: CI
  - OpenDustpan: `pkg/dustpan/jobservice.go`, `pkg/dustpan/jobs.go`
- [x] 6.2 Add the new file e2e/job_log_redaction_test.go with the e2e step. It calls the routes `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/log-redactions` (`internal/api/jobs/redact.go:27`) and `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/logs/{phase}` (`internal/api/jobs/routes.go:211`) with a user access token in the console scheme (`Authorization: token`, `authSchemeToken` in `e2e/harness.go:1889`): an ended job with a log, the redaction, the marker in the log route, a repeat gives 409 `job.wrong-state`, an unknown version gives 404 `job.not-found`, and the audit entry holds no text.
  - Check: `make e2e`
  - Confirmed by: CI
  - OpenDustpan: `e2e/job_log_redaction_test.go`
- [x] 6.3 Update the redact section of `docs/guides/jobs.md`: read the version ID, redact, read the log, read the audit entry, and what stays (key shredded, blobs deleted later). A test runs each command. `make docs-lint` passes on each edited guide.
  - Check: `make docs-lint` passes on each edited guide, and the docs command test
  - Confirmed by: CI
  - OpenDustpan: `docs/guides/jobs.md`
- [ ] 6.4 Usability check of `docs/guides/jobs.md`: a person completes the path from the page alone and each error names its command. No file changes: record the result in the pull request.
  - Check: a person's walk through, recorded in the pull request body
  - Confirmed by: the reviewer
  - OpenDustpan: `docs/guides/jobs.md` (read only)
- [ ] 6.5 Run `make check`, then move `openspec/changes/job-artifact-store-redaction/` to the archive with `npx @fission-ai/openspec@1.15.0 archive job-artifact-store-redaction --yes` in the pull request that completes the last task.
  - Check: `make check`
  - Confirmed by: CI
  - OpenDustpan: none
