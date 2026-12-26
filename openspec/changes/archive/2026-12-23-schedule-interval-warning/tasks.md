## 1. Port and stores

- [x] 1.1 Add the cases of a changed interval to the conformance suite in `pkg/durable/durabletest/schedules.go` and a broken store in `pkg/durable/durabletest/mem.go`. Check: `TestScheduleSuiteSensitivity`.
- [x] 1.2 Change the port in `pkg/durable/schedule.go`, and add the entry in `pkg/audit/schedule.go`. Check: `TestMemSchedules`.
- [x] 1.3 Change `internal/store/postgres/durable_schedules.go` and `internal/store/sqlite/durable_schedules.go`, with the row lock in `internal/store/postgres/queries.sql`. Check: `TestDurableScheduleConformance` of each store, and `TestSetScheduleIntervalLocksTheRow` and `TestEnsureScheduleKeepsTheIntervalWithoutItsEntry`.

- [x] 1.4 Refuse an instance ID that can break a log line or that a database refuses, in `pkg/durable/schedule.go`. Check: the hostile cases in `TestDurableScheduleConformance` of each store. The start of a server makes the call, so the refusal is an error of the start and has no audit entry.

## 2. Server

- [x] 2.1 Log the warning from `pkg/durable/scheduler.go` and `pkg/dustpan/dustpan.go`. Check: `TestEnsureWarnsOfAChangedInterval`, and `TestStartRecordsAChangedInterval` in `pkg/dustpan/schedules_internal_test.go`.

## 3. User path

- [x] 3.1 Describe the warning in `docs/guides/several-instances.md` and the entry in `docs/guides/audit-log.md`. Check: `make docs-lint` passes.
- [x] 3.2 Add the e2e step `TestBinaryScheduleInterval` in `e2e/schedule_interval_test.go`. Check: `E2E_SERVER=binary go test -tags e2e -run TestBinaryScheduleInterval ./e2e/` passes.
- [x] 3.3 Usability check: the log line and the audit API each name the schedule, both intervals and the instance. Check: the e2e step reads both.
