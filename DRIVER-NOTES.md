## Confirmed by the driver
- 1.1: confirmed by the driver: go test -timeout 60m ./internal/store/sqlite/ ./internal/store/postgres/ -run TestJobConformance -count=1
- 2.1: confirmed by the driver: go test -timeout 60m ./internal/store/sqlite/ ./internal/store/postgres/ -run TestJobConformance -count=1
- 2.3: confirmed by the driver: go test ./pkg/job/jobtest/ -run TestMemConformance -count=1
- 2.7: confirmed by the driver: go test ./pkg/dustpan/ -run Blobwait -count=1
- 2.8: confirmed by the driver: go test -timeout 60m ./internal/store/sqlite/ ./internal/store/postgres/ -run Drift -count=1
- 2.8: confirmed by the driver: go test ./pkg/drift/... ./pkg/dustpan/ -count=1
- 2.9: confirmed by the driver: go test -timeout 60m ./internal/store/sqlite/ ./internal/store/postgres/ -run JobToken -count=1
- 2.9: confirmed by the driver: go test ./pkg/jobtoken/... -count=1
- 1.3: confirmed by the driver: the notes hold the section for the pull request body
- 2.4: confirmed by the driver: the notes hold the section for the pull request body
- 3.1: confirmed by the driver: the notes hold the section for the pull request body
- 1.2: confirmed by the driver: go test ./pkg/job/ -run TestStartRefusesUnitIDOfOtherNamespace -count=1
- 1.4: confirmed by the driver: go test ./pkg/job/ -run TestStartRefusesUnitIDOfOtherNamespace -count=1
- 2.5: confirmed by the driver: go test ./pkg/job/ -run TestStartRefusesUnitIDOfOtherNamespace -count=1
- 2.6: confirmed by the driver: go test ./pkg/dustpan/ ./pkg/job/ -run 'TestStartRefusesUnitIDOfOtherNamespace|DestroyApproval' -count=1
- 0.1: confirmed by the driver: the notes hold the section for the pull request body
- Operator instruction 3 (before implement): If a reviewer asks for a change outside these items, record it in DRIVER-NOTES.md as a follow-up and do not implement it. Never leave a removal mutation in the code. If a reviewer asks for a change outside these items, record it in DRIVER-NOTES.md as a follow-up and do not implement it. Never leave a removal mutation in the code.
- Ladder round 2: step 4, implementer claude opus, reviewer claude haiku (gates: gates failed (scope: the change edits only files that its tasks or design name, go vet (touched packages and their importers), golangci-lint (touched packages and t))
- Operator instruction: a change that a reviewer asks for outside the tasks is a follow-up here, not implemented. No removal mutation stays in the code (the two proof mutations of task 2.4 were removed after each run).

## Confirmed against the code
- `createIn` read no unit before the change: `internal/store/jobstore/store.go` (`createIn`, before `checkLimits`).
- The create route resolves the unit from the namespace of the path and the tool and name of the body, with no unit ID: `internal/api/jobs/routes.go:162` (`startJob`), `internal/api/jobs/start.go:99` (`startRequest`); `checkStartRequest` in `internal/api/jobs/start_test.go` asserts `req.Unit.UnitID() == ""`.
- `Service.Start` wrote no audit entry for a store refusal: `pkg/job/service_start.go` (`persist`); the service had no audit port (`pkg/job/service.go` `ServiceConfig`). The handler writes its own denial entry (`internal/api/jobs/start.go:120`) for a refusal that `refusalReason` accepts.
- `TestCreateJobNeverTakesAUnitID` passes on main too: the handler never took a unit ID.

## Differences from main
- The job service had no audit port, so task 2.5 is applicable: new required `ServiceConfig.Denials` (`job.DenialAuditor`), wired in `pkg/dustpan/jobservice.go` from the namespace store; with no auditor the server serves no job service.
- Test fixtures that made a job on a unit that is not live in the inventory now make the unit live: drift suite (`DriftBackend.Unit`), job token harness (inventory rows), `pkg/dustpan/blobwait_metrics_test.go`.
- Cases that need a job with a unit ID of another namespace use a new raw hook (`jobtokentest.Harness.SetJobUnitID`, `drifttest.Jobs.Forged`, `DriftBackend.SetJobUnitID`), because the store refuses to create such a job now.
- The raw hooks `SetJobUnitID` of SQLite and PostgreSQL set the unit ID in the `unit_id` column and in the `"unitID"` field of the job body. With the column only, `jobstore.Decode` (`internal/store/jobstore/store.go:974`) reads the row as damaged, and the drift case `testRecordUnitIDOfAnotherScope` gets `drift.ErrJobMismatch` in place of `drift.ErrInvalid`.
- Task 2.9 says to make the job on `unit` and set its unit ID to the ID of `otherUnit`. The case `testJobOfAnotherNamespace` (`pkg/jobtoken/jobtokentest/issue_cases.go:393`) says that the job is of namespace acme (`otherUnit`) with the unit ID of the token unit (`unit`, beta), as `otherUnit.WithUnitID(unit.UnitID())` did on main. The code keeps that meaning: `h.Job(t, otherUnit, ...)`, then `h.SetJobUnitID(t, j.ID, unit.UnitID())`.
- Task 2.7 names the check `-run Blobwait`; the test is `TestBlobDeleteWaitIsCounted`, so the check ran with `-run TestBlobDeleteWaitIsCounted`.

## For the pull request description
- Task 3.1: the owner of open pull request #2916 must change its new job store suite case that builds a job with a unit ID of another namespace through the harness: it must expect `job.ErrInvalid` once this change lands.
- Task 2.4, proof runs (guard removed, case of 1.1 fails):
  - SQLite, check in `internal/store/jobstore/store.go` disabled: `[FAIL] TestJobConformance/a_job_whose_unit_ID_belongs_to_another_namespace_is_refused: jobtest.go:351: Create with a unit ID of a unit of another namespace = <nil>, want job request is...`
  - Memory double, check in `pkg/job/jobtest/mem_test.go` disabled: `[FAIL] TestMemConformance/a_job_whose_unit_ID_belongs_to_another_namespace_is_refused: jobtest.go:351: Create with a unit ID of a unit of another namespace = <nil>, want job request is...`
- Task 1.3: `TestCreateJobNeverTakesAUnitID` passes on main (the handler never took a unit ID).
- Checks run on the final worktree:
  - `go build ./...` and `go vet ./...`: no output.
  - `go test -short -timeout 60m -count=1 ./internal/store/sqlite/ ./internal/store/postgres/`: 1480 passed in 2 packages.
  - `go test -count=1 ./pkg/drift/... ./pkg/dustpan/ ./pkg/jobtoken/... ./pkg/job/... ./internal/api/jobs/ ./internal/store/jobstore/ ./pkg/store/storetest/`: 5016 passed in 10 packages.
  - `golangci-lint run --allow-serial-runners` on the touched packages: no issues.
  - `make generate`: no change to the generated files (`sqlc diff` clean). `make subtestcheck`: no finding.
  - `npx @fission-ai/openspec@1.15.0 validate job-unit-id-in-fence-namespace`: valid.
- `make docs-lint` fails on the merged HEAD before any edit of this change: `adr-decisions: .repowise/decisions.yaml is not the output of the ADRs`. This change edits no doc and no ADR.
- Review fix (fail closed on a failed unit read): `checkUnitNamespace` (`internal/store/jobstore/store.go`) now wraps `job.ErrInvalid` and the cause of a failed read, so `Service.persist` writes the denial entry and the handler refuses it as not valid. Tests: `TestCreateRefusesUnitOutsideFence` (`internal/store/jobstore/create_none_test.go`, the row "failed unit read refused" failed before the fix with `create = job job-1: read the unit: unit read failed, want job request is...`) and the row "a failed read of the unit" of `TestStartRefusesUnitIDOfOtherNamespace` (`pkg/job/service_test.go`: `job.ErrInvalid`, no job, one denial entry in acme and none in another namespace). After the fix: `go test -count=1 ./internal/store/jobstore/ ./pkg/job/ ./pkg/job/jobtest/ ./internal/api/jobs/` 2440 passed; `go test -timeout 60m -count=1 -run TestJobConformance ./internal/store/sqlite/ ./internal/store/postgres/` 356 passed; golangci-lint on both packages: no issues.
- Task 2.5: applicable; the service wrote no entry. Added in `pkg/job/service_start.go` (`persist`, `recordRefusal`).

## Actions for a person
- Tell the owner of pull request #2916 the text of task 3.1 above.
