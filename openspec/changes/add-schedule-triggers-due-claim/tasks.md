## 0. Confirm against the code first

- [x] 0.1 Confirm the store, dispatcher, HTTP adapter and durable scheduler against main. The PR records the existing claim and slot helpers.

## 1. Failing tests first

- [x] 1.1 Verify the existing cases for double claims, foreign slots and missed slots in `pkg/trigger/triggertest/claim.go`. `TestTriggerConformance` passed on SQLite and PostgreSQL.
- [x] 1.2 Verify that `Dispatcher.Scheduled` refuses both a different minute and a fractional instant with `ErrInvalid` before the starter runs. Both started jobs before the fix. `go test -race ./pkg/trigger/...` passes the dispatcher conformance suite in memory, and `TestTriggerConformance` passes on SQLite and on a local PostgreSQL 18.
- [x] 1.3a Add parser and Next cases to `internal/cron/cron_test.go`. Check the spread of all four presets in `TestSchedulePresetSpread`. Check the first daily slot on save and re-enable on SQLite and PostgreSQL. Check the exact clock boundary in the shared store transaction.
- [ ] 1.3 Verify the expected failure of `TestSchedulePresetSpread` on main. The new test passes with the code on main. It fails when the last run of the six-hour preset moves one hour earlier.
- [x] 1.4a Check schedule creation and re-enable with no jobs pool. The POST and PUT cases of `TestScheduleTriggerRefusedWithoutRunnerPool` in `internal/api/triggers` returned 201 and 200 on main and wrote once each. Check 409, `runner.pool-required`, both arguments, one denial and no write. Use `TestSchedulePoolReadOrder` and the manager test `TestScheduleTriggerRefusedWithoutRunnerPool` to detect an early pool read or removal of a permission check. Check the row and slot on SQLite and PostgreSQL.
- [ ] 1.4b Check the dispatcher when a due slot has no jobs pool. The existing conformance case `caseScheduledPool` checks one denial with the code and no job. This change does not change that case: the parallel change that refuses a schedule start without a run-as principal changes it. `TestSchedulePoolWrongRow` checks that a row for another namespace or trigger gets `ErrInvalid` and no denial entry.
- [ ] 1.4 Check the missing pool through the production job service after pool deletion. The access gate refuses the server credential before the planner reads pools. `TestScheduleAfterPoolDeletion` on SQLite sees no job and no pool denial. The dispatcher test alone cannot prove this path.
- [ ] 1.4c Check concurrent changes. `TestSchedulePoolWrongRow` and `TestScheduleReplaceChecksOwnerBeforePools` detect removal of the row checks. A mismatched row has no trusted target for a denial entry. Its audit remains unchecked. The pool read and the fresh caller and saver checks precede the fenced write. They do not share its transaction. A pool or grant can change after the last read. A claim does not bind the row to a later dispatch. The durable tick, retries and failure count remain unchecked.

## 2. Build

- [x] 2.1 Verify the existing conditional slot update and claim audit in one fenced transaction. Both adapters under `internal/store` use `triggerstore.ApplyClaim`. `TestTriggerConformance` covers preflight, duplicate and concurrent claims and catch-up. `TestMoveNextSlotComparesTheOldValue` checks the conditional update. In SQLite and PostgreSQL, `TestClaimDueAuditRollback` forces the audit insert to fail after the move. The slot stays due with no new entry. Retrying that slot advances it once with one entry. A repeat returns `ErrNotDue`.
- [ ] 2.1a Add shared SQLite and PostgreSQL cases first. Use fixed store clocks for every case below. Keep the public claim suite green, including skipped periods, successive claims and the skew boundary.
- [ ] 2.1b Add revisions and pending rows. Race two internal claims. Check one cursor move, pending row and audit together. Fail the pending insert and check that none commit.
- [ ] 2.1c Restart before admission. Race two retries just before and at two minutes. Check no early retry, then one takeover, the same key, a new token and no cursor move. Check latest-only catch-up after settlement.
- [ ] 2.1d Race saves and fence changes against each write. Include equal-slot rebinding, stale edits and stale holders. Check old and new slot evidence and no stale start or counter change.
- [ ] 2.1e Keep admission blocked pending current authority support. Test rollback before job commit and lost replies after commit. Require one plan, receipt and success audit even after restart.
- [ ] 2.1f Isolate revoked grants, missing pools and failed reads. Check no protected read after denial, exact errors, one scoped denial per refusal and no job. Keep the current ErrRunAs path covered separately. Check retry counts, success reset, one pause notification at five and explicit resume.
- [ ] 2.1g Test upgrade and restore. Reject malformed rows, wrong namespace, unit, owner, binding or token and uncertain receipts independently. Check no replay, leaked input or success metadata.
- [ ] 2.2 Verify admission at start, including the run-as grant, lease, pause and current frequency. `Scheduled` checks `IsSlot` on the row it read. A change after that read can invalidate the slot. Bind the check to the claim or start transaction. Schedule triggers lack a run-as principal (ADR 369 decision 7). Keep the `ErrRunAs` refusal and one `trigger.run-as-denied` entry (ADR 370 decision 1) and the job starter's refusal of automatic sources until admission is defined and verified.
- [ ] 2.3 Wire the durable `trigger.schedule` tick each minute (ADR 267 decision 18). Use the tick time, claim the latest due slot for one catch-up run and record each skipped slot with the trigger, slot and reason. `Scheduled` writes no record when it refuses a foreign slot with `ErrInvalid`. Verify minute ticks and catch-up in the durable suite.
- [ ] 2.4 Add the docs page for schedule triggers in the NEW file docs/triggers/schedule.md. Check: `make docs-lint` passes

## 3. Side effects (computed from main)

- [ ] 3.1 Set the round-trip budgets of each request flow that the change adds or changes, in `internal/servertest/roundtrips_conflict_test.go`, `internal/servertest/roundtrips_model_test.go`, `internal/servertest/roundtrips_test.go`. Check: the named files change in the same pull request

## 4. Definition of done

- [ ] 4.1 Check the trigger routes declare their actions, and that the tick has no public route. Check: Route test lists the actions
- [ ] 4.2 Add an e2e step in the NEW file e2e/schedule_trigger_test.go: save a daily trigger with `POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` with a personal token of a namespace administrator, then read the job with `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}`. Check: e2e step shows one plan job with source kind schedule.
- [ ] 4.3 Agent pre-run (human run-through in person-steps (add-schedule-triggers-due-claim 4.3)): Run a usability check of the docs page, with each error naming one command. Check: The persona follows the page alone. Record the transcript in the pull request body.
- [ ] 4.4 Run make check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
