## 0. Confirm against the code first

- [x] 0.1 Confirm the store, dispatcher, HTTP adapter and durable scheduler against main. The PR records the existing claim and slot helpers.

## 1. Failing tests first

- [x] 1.1 Verify the existing cases for double claims, foreign slots and missed slots in `pkg/trigger/triggertest/claim.go`. `TestTriggerConformance` passed on SQLite and PostgreSQL.
- [x] 1.2 Verify that `Dispatcher.Scheduled` refuses both a different minute and a fractional instant with `ErrInvalid` before the starter runs. Both started jobs before the fix. `go test -race ./pkg/trigger/...` passes the dispatcher conformance suite in memory, and `TestTriggerConformance` passes on SQLite and on a local PostgreSQL 18.
- [x] 1.3a Add parser and Next cases to `internal/cron/cron_test.go`. Check the spread of all four presets in `TestSchedulePresetSpread`. Check the first daily slot on save and re-enable on SQLite and PostgreSQL. Check the exact clock boundary in the shared store transaction.
- [ ] 1.3 Verify the expected failure of `TestSchedulePresetSpread` on main. The new test passes with the code on main. It fails when the last run of the six-hour preset moves one hour earlier.
- [x] 1.4 Add the failing tests `TestScheduleTriggerRefusedWithoutRunnerPool` and `TestDueSlotWithoutRunnerPoolStartsNoJob` in pkg/trigger/schedule_pool_test.go for the requirements of a missing runner pool: the 409 answer with `runner.pool-required` and its errorArgs, and no write. The due test reads the audit entry with the code. One row: a caller without the action, in a namespace with no runner pool, gets the existing denial (403 or 404), never 409. A mutant that moves the pool check before the authorization check fails that row. Check: `go test ./pkg/trigger/... -run 'TestScheduleTriggerRefusedWithoutRunnerPool|TestDueSlotWithoutRunnerPoolStartsNoJob'` fails on main. Done with the run-triggers change, which owns the check for every kind: `TestTriggerRefusedWithoutRunnerPool` saves a schedule trigger in each row, in `pkg/trigger` and in `internal/api/triggers`. With the change of task 2.2, a due slot gets the run-as refusal of a schedule start before any pool check, and `caseScheduledPool` of the trigger conformance suite checks that no job starts and that the entry is written.

## 2. Build

- [ ] 2.1 Implement ClaimDue (NEW) in the trigger.Store port at pkg/trigger/ports.go:23 and in each store adapter under pkg/store as one conditional update with a 2 minute lease. Check: `go test -timeout 60m ./pkg/trigger/... ./pkg/store/...` passes
- [ ] 2.2 Verify the run-as grant, lease and pause when wiring the tick. The dispatcher now checks the current frequency with `IsSlot` and passes `job.SourceSchedule` to the starter. This check alone does not establish a claim. Open gap: `Scheduled` checks the frequency of the row that `load` read. A frequency change that commits after that read and before the start still starts the old slot. Close it with a check in the same transaction as the start, or with the claim.
- [ ] 2.3 Wire the durable schedule trigger.schedule (NEW) to Dispatcher.Scheduled each minute in the NEW file pkg/trigger/schedule.go. BLOCKED by run-triggers for the trigger record that the tick reads. `Scheduled` writes no record when it refuses a foreign slot with `ErrInvalid`. The tick must record each skipped slot with the trigger, the slot and the reason. Check: `go test ./pkg/durable/...` passes for one tick each minute and one catch-up run
- [ ] 2.4 Add the docs page for schedule triggers in the NEW file docs/triggers/schedule.md. Check: `make docs-lint` passes

## 3. Side effects (computed from main)

- [ ] 3.1 Set the round-trip budgets of each request flow that the change adds or changes, in `internal/servertest/roundtrips_conflict_test.go`, `internal/servertest/roundtrips_model_test.go`, `internal/servertest/roundtrips_test.go`. Check: the named files change in the same pull request

## 4. Definition of done

- [ ] 4.1 Check the trigger routes declare their actions, and that the tick has no public route. Check: Route test lists the actions
- [ ] 4.2 Add an e2e step in the NEW file e2e/schedule_trigger_test.go: save a daily trigger with `POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` with a personal token of a namespace administrator, then read the job with `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}`. Check: e2e step shows one plan job with source kind schedule.
- [ ] 4.3 Agent pre-run (human run-through in person-steps (add-schedule-triggers-due-claim 4.3)): Run a usability check of the docs page, with each error naming one command. Check: The persona follows the page alone. Record the transcript in the pull request body.
- [ ] 4.4 Run make check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
