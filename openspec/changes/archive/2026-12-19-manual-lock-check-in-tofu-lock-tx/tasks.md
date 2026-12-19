## 1. Fix

- [x] 1.1 Refuse a new tool lock under a manual lock in `saveWorkspaceRow` of `internal/store/sqlite/workspaces.go` and `internal/store/postgres/workspaces.go`. Removal tests: removing the call, the pass of a held lock, or the phase rule fails the cases of `pkg/manuallock/manuallocktest/toollock.go` on both stores. Check: `go test -timeout 60m -run TestManualLockConformance ./internal/store/sqlite/ ./internal/store/postgres/` passes.
- [x] 1.2 Give the store the phase of the job from each lock request in `pkg/workspace/service.go`. Removal tests: keeping the pass of the caller, or leaving out the pass on any of the three paths, fails `TestALockRequestGivesTheStoreThePhaseOfItsJob`. Check: `go test ./pkg/workspace/` passes.
- [x] 1.3 Update `docs/guides/manual-locks.md`. Check: `make docs-lint` passes.
- [x] 1.4 `make check` reports zero findings. Confirmed by: CI.
