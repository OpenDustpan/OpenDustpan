## Confirmed by the driver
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

## For the pull request description
- Task 3.1: the owner of open pull request #2916 must change its new job store suite case that builds a job with a unit ID of another namespace through the harness: it must expect `job.ErrInvalid` once this change lands.
- Task 2.4, proof runs (guard removed, case of 1.1 fails):
  - SQLite, check in `internal/store/jobstore/store.go` disabled: `[FAIL] TestJobConformance/a_job_whose_unit_ID_belongs_to_another_namespace_is_refused: jobtest.go:351: Create with a unit ID of a unit of another namespace = <nil>, want job request is...`
  - Memory double, check in `pkg/job/jobtest/mem_test.go` disabled: `[FAIL] TestMemConformance/a_job_whose_unit_ID_belongs_to_another_namespace_is_refused: jobtest.go:351: Create with a unit ID of a unit of another namespace = <nil>, want job request is...`
- Task 1.3: `TestCreateJobNeverTakesAUnitID` passes on main (the handler never took a unit ID).
- Task 2.5: applicable; the service wrote no entry. Added in `pkg/job/service_start.go` (`persist`, `recordRefusal`).

## Actions for a person
- Tell the owner of pull request #2916 the text of task 3.1 above.
