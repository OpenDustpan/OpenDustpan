## 0. Confirm against the code first

- [x] 0.1 Read each fact of "What main lacks" on main. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

Each security test sends hostile input to one layer, as if the other layers failed. Each guard has a mutant: remove the guard and the named test fails. The pull request body lists each mutant and the test that kills it.

- [x] 1.1 SECURITY. Service table in `pkg/workspace/lock_binding_write_test.go`: the declare, the streamed write and the restore under a bound lock, with the same rows (the token and the job that took the lock, another token, another job, an empty token, a caller that names no token, an access token under a job lock, a job token under a token lock, a lock with no binding, a lock of another subject). Check: `TestDeclareUnderABoundLockNeedsItsTokenOrJob`, `TestStreamedWriteUnderABoundLockNeedsItsTokenOrJob` and `TestRestoreUnderABoundLockNeedsItsTokenOrJob` fail on main and pass after.
- [x] 1.2 SECURITY. TFE handler tables in `internal/api/tfe/state_lock_binding_test.go`: the declare and the restore answer 409 with one denied `unit:write` entry and no guard check, the handler passes the token to the service, and a refusal of the service writes the entry. Check: `TestDeclareBindsTheLockToTheTokenThatTookIt`, `TestDeclareBindsTheLockToTheJobThatTookIt`, `TestDeclarePassesTheTokenOfTheCaller`, `TestDeclareAuditsTheBindingRefusalOfTheService`, `TestRestoreUnderABoundLockNeedsItsTokenOrJob` and `TestRestoreAuditsTheBindingRefusalOfTheService` pass, and each fails on its mutant.
- [x] 1.3 SECURITY. HTTP backend handler table in `internal/api/tofuhttp/lock_binding_test.go`. Check: `TestStateWriteUnderABoundLockNeedsItsTokenOrJob`, `TestStateWritePassesTheTokenOfTheCaller` and `TestStateWriteAuditsTheBindingRefusalOfTheService` pass, and each fails on its mutant.
- [x] 1.4 The server test `TestStoredTokensOfOneSubjectShareNoLock` in `internal/servertest/stored_token_lock_test.go` expects 409 on the declare of token B, the denied entry, and the binding of a new lock after a force-unlock. Check: it passes on PostgreSQL.

## 2. Implementation

- [x] 2.1 SECURITY. Add `Lock.Bound` and `Workspace.refuseOtherBinding` in `pkg/workspace/workspace.go`, and call it in the declare (`pkg/workspace/service.go`), the restore (`pkg/workspace/service.go`) and the streamed write (`pkg/workspace/write_state.go`). Check: the tests of 1.1.
- [x] 2.2 SECURITY. Refuse the declare and the restore in `internal/api/tfe/state_write.go` and `internal/api/tfe/states.go` before the gates, pass the token with `WithLockToken`, and write the denied entry (`internal/api/tfe/locks.go`). Check: the tests of 1.2.
- [x] 2.3 SECURITY. Refuse the streamed write in `internal/api/tofuhttp/state_write.go` before the gates, pass the token, and write the denied entry. Check: the tests of 1.3.

## 3. User path

- [x] 3.1 e2e step in `e2e/lock_token_binding_test.go`: one person with two tokens; token A locks; OpenTofu with token B runs `tofu apply -lock=false` and fails with the lock conflict; the audit log holds the denied entry; token B cannot unlock; token A unlocks; the apply of token B then passes. Check: `TestLockBindsTheTokenThatTookIt` passes on SQLite and PostgreSQL.
- [x] 3.2 Docs: `docs/guides/state-write-gates.md` says which token writes under a lock, shows the OpenTofu message, and names the way out. Check: `make docs-lint` passes.
- [x] 3.3 Usability check: from the docs page, a person who sees the OpenTofu message finds the cause and the way out (let the run of the token that holds the lock end, or `tofu force-unlock` with `unit:write-forced`). Check: the pull request body records the check.

## 4. Checks

- [x] 4.1 `make test-changed`, `golangci-lint run ./...` and `golangci-lint run --build-tags e2e,journalrecording ./...`. Check: the pull request body holds the output.
- [x] 4.2 Confirmed by: CI. `make check` passes with zero findings.
