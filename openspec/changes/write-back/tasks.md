## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add failing spec tests in NEW file pkg/job/writeback_test.go (the package pkg/job holds the job service and the trailer `TrailerJob` in pkg/job/job.go) for commit with trailer, refusal of non-config paths, stale base, and retryable forge error. Check: `go test ./pkg/job/ -run TestWriteBackCommitsEditWithTrailer -count=1`
- [ ] 1.2 Add failing conformance tests of the Forge fake in NEW file pkg/forge/forgetest/retry_classes_test.go for the retryable and refused classes. The task adds the NEW top-level test `TestForgeFakeRetryClasses` in a `_test.go` file of `pkg/forge/forgetest`, so that the Check runs it. Check: `go test ./pkg/forge/forgetest/ -run TestForgeFakeRetryClasses -count=1`
- [ ] 1.3 Add the failing tests `TestWriteBackEditRefusedWithoutRunnerPool` and `TestDeliverWithoutRunnerPoolMakesNoForgeWrite` in NEW file pkg/job/writeback_pool_test.go for the requirements of a missing runner pool: the 409 answer with `runner.pool-required` and its errorArgs, no job and no forge write. The due test reads the failed job and the audit entry with the code. One row: crash after the commit, last pool deleted, retry; the job records the one commit and is not failed with `runner.pool-required`. The sentinel `runner.ErrPoolRequired` and the code come from the change that lands first of the branch `pm/runner-required-server-actions` (pull request 4743, open) (for example `openspec/changes/ephemeral-units`); reuse them, or add them if no such change is on main yet. Check: `go test ./pkg/job/ -run 'TestWriteBackEditRefusedWithoutRunnerPool|TestDeliverWithoutRunnerPoolMakesNoForgeWrite' -count=1` fails on main.
- [ ] 1.4 Add the failing handler test `TestWriteBackEditPoolCheckAfterAuthorization` in internal/api/jobs/start_test.go, the handler test of the job start route `POST /api/dustpan/v1/namespaces/{namespace}/jobs` in internal/api/jobs/routes.go. One row: a caller without the action, in a namespace with no runner pool, gets 403 and not 409. A mutant that moves the pool check before the authorization check fails that row. Check: `go test ./internal/api/jobs/ -run TestWriteBackEditPoolCheckAfterAuthorization -count=1` fails on main.

## 2. Side effects (computed from main)

- [x] 2.1 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 3. Definition of done

- [ ] 3.1 Implement the write-back deliver phase on the durable runner with base-commit read and job trailer. Check: `go test ./pkg/job/ -run TestWriteBack -count=1`
- [ ] 3.2 Wire the edit route with the unit write action and the audit entry. The task adds the NEW top-level test `TestWriteBackRoutes` in a `_test.go` file of `internal/api/jobs` (the jobs API handler, routes in internal/api/jobs/routes.go), so that the Check runs it. Check: `go test ./internal/api/jobs/ -run TestWriteBackRoutes -count=1`
- [ ] 3.3 Add e2e step with the real binary over TLS against the fake forge: edit, commit with trailer, plan shows edit, retryable error retries, refused error fails. Check: BLOCKED by the job start route of add-job-service-routes-start-1 and the fake GitHub forge connection credential of docs/guides/connect-github.md; once both exist, run `make e2e E2E_RUN=write-back`.
- [ ] 3.4 Write the docs page for API config edits and write-back commits. Check: Add the new file docs/guides/unit-config-edits.md and check each command renders as written. `make docs-lint` passes on each edited guide.
- [ ] 3.5 Run the usability check from the docs page alone and the full check. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only).
