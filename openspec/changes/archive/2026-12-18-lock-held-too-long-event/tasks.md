## 0. Confirm against the code first

- [x] 0.1 Read each fact of "What main already does" at its file and function on main, and record each difference in the pull request body. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [x] 1.1 Add the tests of the check in `internal/lockwatchsvc/lockwatchsvc_test.go` (NEW): 61 minutes with the default limit, the bound at the limit, runs and instances, a lock taken again, the namespace limit, manual locks on a unit, a collection and the namespace, both locks on one unit, paging, a fenced namespace, and each failing dependency. Check: `go test -race ./internal/lockwatchsvc/` passes; the package does not build on main (no `lockwatchsvc`, no `notify.LockHeldTooLong`).
- [x] 1.2 Add the hostile table in `internal/lockwatchsvc/hostile_test.go` (NEW): hostile limit values at `ParseLimit` (the boundary), at the declaration check (the settings layer) and at the check of the locks (the point of use), and rows and manual lock objects of another namespace, an unknown kind and objects that do not parse. Check: `go test -race -run 'Hostile|Another|DoesNotParse' ./internal/lockwatchsvc/` passes.

## 2. Implementation

- [x] 2.1 Rename the catalog type to `notify.LockHeldTooLong` ("lock.held-too-long") in `pkg/notify/notify.go`, and regenerate `internal/tools/sdksurface/api.txt` with `go run ./cmd/sdksurface -write`. Check: `go test ./pkg/notify/ ./internal/tools/sdksurface/...` passes.
- [x] 2.2 Add `internal/lockwatchsvc/settings.go` (NEW) with `SettingLimit`, `ParseLimit` and `SettingDeclarations`, and add the declaration to the settings resource in `pkg/dustpan/settings_resource.go`. Guard removal tests: removing the range check fails `TestParseLimitRefusesHostileValues`; removing the space check fails it too; removing the declaration check fails `TestTheDeclarationRefusesHostileValues`; parsing the effective value without `ParseLimit` fails `TestAStoredLimitThatDoesNotParseSendsNothing`. The check reports no authorization decision, so no denial audit entry applies; the settings route writes its own failure entry for a refused value. Check: `go test ./internal/lockwatchsvc/`.
- [x] 2.3 Add `internal/lockwatchsvc/lockwatchsvc.go` (NEW) with the check. Guard removal tests: the namespace check of a row, the namespace check of a namespace lock and of a collection or unit lock object, and the refusal of an unknown kind each fail `TestRowsOfAnotherNamespaceGiveNoNotification`. Check: the mutation table in the pull request body.
- [x] 2.4 Wire the check in `pkg/dustpan/lockwatch.go` (NEW), `pkg/dustpan/dustpan.go` and `pkg/dustpan/schedules.go`: the schedule `lock-held-too-long` once each minute, when the server has namespaces, an inventory, settings and a notification outbox. Check: the e2e step of task 4.1.

## 3. Docs

- [x] 3.1 Add `docs/guides/long-held-locks.md` (NEW), its line in `README.md` and in `docs/commands-pending-pages.txt`, and the type in `docs/reference/notification-destinations-api.md`. Check: `make docs-lint` passes.

## 4. Definition of done

- [x] 4.1 Add the e2e step `e2e/long_held_locks_test.go` (NEW) on both stores: the default with its source, refused values, a change to `1m`, an OpenTofu lock through the TFE-compatible API, one chat message for the lock after the limit, and no second message after two more checks. Check: `go test -tags e2e -run TestLongHeldLocksE2E ./e2e/` passes on SQLite and PostgreSQL.
- [x] 4.2 Usability check: follow the page from the settings read to the delivery. Check: the e2e step runs the steps of the page in its order.
- [x] 4.3 `make check` reports zero findings. Confirmed by: CI.
