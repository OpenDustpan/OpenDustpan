## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [x] 1.1 The test-only 10 s interval has no code path in the binary. Main sets it with a trigger in the test database only (`e2e/ha_schedules_test.go`, `haFastSchedules`), so a production build cannot use it and no constructor needs a refusal test. This replaces the test-only constructor of the first draft. Check: `rg -n 'interval_ms := 10000' e2e/` finds the trigger, and no file outside `e2e/` sets a 10 s schedule interval.
- [x] 1.2 Two workers race the claim of one tick, and only one wins. Main has this case in the durable schedule conformance suite (`pkg/durable/durabletest/schedules.go`, `testTickRace`, "concurrent claims of one tick give one operation"), with the missed-tick and clock-skew cases. The suite runs on SQLite and PostgreSQL (`internal/store/sqlite/durable_test.go`, `internal/store/postgres/durable_test.go`). Check: `go test ./pkg/durable/...` passes, and the store suites pass with `-timeout 60m`.

## 2. Implementation

- [x] 2.1 The exit-test step is on main: `e2e/ha_schedules_test.go` (`haSchedules`, step "6 schedules" of `TestHighAvailability`). It sets the 10 s interval, restarts the three instances behind the proxy, runs 60 s, and checks one durable_operations row for each start key and one claim in the logs of all instances for each operation. It reads the database directly, not `ANY /api/server/instances`: the instance list has no tick operations. Check: `make e2e-ha` step "6 schedules" passes.

## 3. Side effects (computed from main)

- [x] 3.1 No request flow changes. The step adds no route and no request, so the round-trip budgets stay as they are. Check: the pull request changes no file under `internal/servertest/roundtrips*`.
- [x] 3.2 No API change, so `internal/api/apidesc/openapi.json` and the clients stay as they are. Check: the pull request changes no generated file.

## 4. Definition of done

- [x] 4.1 Wiring and route: no new route. `ANY /api/server/instances` keeps its declared actions. Check: the pull request changes no route.
- [x] 4.2 e2e step against the real proxy and three serve binaries. Check: `make e2e-ha` step "6 schedules" passes on three serve binaries.
- [x] 4.3 Docs page with measured figures, date, and no SLA. Check: docs/guides/high-availability.md states the measured tick figures with the date and no SLA wording.
- [x] 4.4 Run all checks. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only).
