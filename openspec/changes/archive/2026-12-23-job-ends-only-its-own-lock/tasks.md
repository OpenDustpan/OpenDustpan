## 1. Fix

- [x] 1.1 SECURITY. Refuse in `pkg/workspace/workspace.go` and `pkg/workspace/service.go` each unlock and force-unlock by a job of a lock that does not name this job. Removal tests: `TestForceUnlockByAJobKeepsTheLockOfAnotherJob` and `TestUnlockLockByAJobNeedsItsOwnLock` in `pkg/workspace` fail without the check. The adapters write the denied entry of this refusal: `TestForceUnlockAuditsTheJobRefusalOfTheService` in `internal/api/tofuhttp`, and the row "a refusal of the service" in `internal/api/tfe`. Check: `go test ./pkg/workspace/` passes.
- [x] 1.2 SECURITY. Refuse the same in `internal/api/tofuhttp/state_write.go` and `internal/api/tofuhttp/locks.go`, with the holder and the way out. Removal test and denied entry: `TestUnlockByAJobNeedsItsOwnLock`. Check: `go test ./internal/api/tofuhttp/` passes.
- [x] 1.3 SECURITY. Refuse the same in `internal/api/tfe/state_write.go` and `internal/api/tfe/locks.go`, with the holder and the way out. Removal test and denied entry: `TestForceUnlockByAJobKeepsTheLockOfAnotherJob`. Check: `go test ./internal/api/tfe/` passes.
- [x] 1.4 Turn the tests in `pkg/dustpan/jobtoken_state_gate_route_test.go` that expect the case into tests of the refusal. Check: `go test -run 'TestAJobNeverEndsTheLockOfAnotherPerson|TestJobTokenStateGate' ./pkg/dustpan/` passes.
- [x] 1.5 Add the OpenTofu CLI steps and the direct request to `e2e/job_token_state_test.go`. Check: `go test -tags e2e -run 'TestJobTokenState$' ./e2e/` passes.
- [x] 1.6 Update `docs/guides/state-write-gates.md`, `docs/guides/audit-log.md` and `docs/release-notes/unreleased.md`. Check: `make docs-lint` passes.
- [x] 1.7 Run the full check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
