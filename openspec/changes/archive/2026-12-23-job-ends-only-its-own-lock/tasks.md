## 1. Fix

- [x] 1.1 SECURITY. Refuse in `pkg/workspace/workspace.go` and `pkg/workspace/service.go` each unlock and force-unlock by a job of a lock that does not name this job. Removal tests: `TestJobWritesStateOnlyWithThePortsAnswer` and `TestJobUnlockChecksTheJobFirst` in `pkg/workspace` fail without the check. Both adapters check the audit of a force-unlock refusal with `TestForceUnlockNamesTheJobToTheService`. Check: `go test ./pkg/workspace/` passes.
- [x] 1.2 SECURITY. Refuse the same in `internal/api/tofuhttp/state_write.go` and `internal/api/tofuhttp/locks.go`, with the refusal of the forced action. Removal test and denied entry: `TestJobChecksBeforeLockID`. Check: `go test ./internal/api/tofuhttp/` passes.
- [x] 1.3 SECURITY. Refuse the same in the TFE-compatible route and `internal/api/tfe/locks.go`, with the safe holder name for an ordinary unlock. Removal tests and denied entries: `TestJobForceUnlockStopsBeforeTheService` and `TestUnlockByAJobNeedsItsOwnLock`. Check: `go test ./internal/api/tfe/` passes.
- [x] 1.4 Keep the phase refusal in `pkg/dustpan/jobtoken_state_gate_route_test.go` and check both phases with a lock of another person. Check: `go test -run 'TestAJobNeverEndsTheLockOfAnotherPerson|TestJobTokenStateGate' ./pkg/dustpan/` passes.
- [x] 1.5 Add the OpenTofu CLI steps and the direct request to `e2e/job_token_state_test.go`. Check: `go test -tags e2e -run 'TestJobTokenState$' ./e2e/` passes.
- [x] 1.6 Update `docs/guides/state-write-gates.md`, `docs/guides/audit-log.md` and `docs/release-notes/unreleased.md`. Check: `make docs-lint` passes.
- [x] 1.7 Run the full check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
