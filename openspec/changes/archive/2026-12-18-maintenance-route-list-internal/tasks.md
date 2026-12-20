## 1. Move the list

- [x] 1.1 Move `ReducingRoute` and `ReducingRoutes` from `pkg/maintenance/reducing.go` to `internal/reducingroute/reducingroute.go`, with its list tests in `internal/reducingroute/reducingroute_test.go` and `internal/reducingroute/leak_test.go`. Update the readers: `pkg/dustpan/maintenance.go`, `internal/api/idempotent/idempotent.go`, `internal/api/server/tokens.go`, `internal/store/postgres/idempotency.go`, `internal/store/sqlite/idempotency.go`, `pkg/dustpan/maintenance_reducing_internal_test.go`, `internal/api/runnerpools/routes_test.go`. Regenerate `internal/tools/sdksurface/api.txt` with `go run ./cmd/sdksurface -write`. Check: `go run ./cmd/sdksurface` passes.

## 2. Test both directions

- [x] 2.1 Add `TestControlPathWritesAreOnTheList` in `internal/api/server/revocations_test.go`. Check: `go test ./internal/api/server -run 'TestControlPathWritesAreOnTheList|TestReducingRoutesAnswerInMaintenanceMode'` passes, and fails when an entry is removed from the list or a widening route is added to it.
