## 1. The runner protocol

- [x] 1.1 Add `GitCredential.Repository`, `StepEnd.GitRefusals`, `GitRefusal` and its reasons to `pkg/runner/protocol/protocol.go`, and set the fields in each keyed literal. Run `go run ./cmd/sdksurface -write`. Check: `go run ./cmd/sdksurface` passes with no new line in `internal/tools/sdksurface/baseline.txt`.

## 2. The server (`internal/api/runnerapi`)

- [x] 2.1 SECURITY. `gitAddressOf` in `internal/api/runnerapi/session_gitcredential.go`: the repository of the git address. Removal tests: the rows "a git address that is ..." of `TestGitCredential` fail without the check of the path, of the query or of the end of the path. Denial entry test: each row reads the denied entry with the reason `git-address-invalid`.
- [x] 2.2 SECURITY. `checkGitRefusals` in `internal/api/runnerapi/session_gitrefusal.go`, called from `internal/api/runnerapi/session.go`. Removal tests: `TestCheckGitRefusals` and `TestStepEndHostileGitRefusals` fail without a check or without the call. Denial entry test: `TestStepEndHostileGitRefusals` reads the entry `runner.step.end-refused`.
- [x] 2.3 SECURITY. `recordStepGitRefusals`: the denied entries, the limiter and the retry. The constant `ActionFetch` moves from `internal/gitfetch/errors.go` to `internal/source/source.go`. Removal tests: `TestStepEndGitRefusalEntries` fails without the write or without the limiter, and `TestStepEndGitRefusalAuditFails` fails when a failed append keeps the write. Denial entry test: `TestStepEndGitRefusalEntries` reads the job, the namespace, the unit, the session and the step of the claim.
- [x] 2.4 SECURITY. The key of the limiter, the cleaning of the text, the counts and the one limit of a repository. Removal tests in `internal/api/runnerapi/session_gitrefusal_test.go`: `TestStepEndGitRefusalKeys` (a constant in place of the step or of the session), `TestGitRefusalChangesHostileText` (no cleaning of the repository or of the connection), `TestStepEndGitRefusalFlushesTheLimiter` (no flush), `TestStepEndGitRefusalOverflowFails` (no release after the entry of a full limiter fails), `TestStepEndLongestGitRepositories` (a lower limit), `TestStepEndGitRefusalAbortedRequest` (appends with the context of the request) and `TestStepEndGitRefusalAfterModeChange` (a report refused for the mode of the pool, or no connection in the entry). Denial entry test: each of these tests of a step end reads the denied entries.

## 3. The launcher (`pkg/launcher`)

- [x] 3.1 SECURITY. `RepositoryOf`, `ValidRepository`, `SameRepository`, `gitRequest` and `refusedError` in `pkg/launcher/helper/helper.go`. Removal tests in `pkg/launcher/helper/repository_test.go`: `TestRepositoryOf`, `TestSameRepository`, `TestGitHelperSendsThePath` and `TestGitHelperRefused` fail without their check. Denial entry: none in the helper program; it has no audit store, and the launcher records the refusal.
- [x] 3.2 SECURITY. The comparison and the bounded record in `pkg/launcher/run/helpersrv.go`, and the check of the credential in `pkg/launcher/run/gitcredential.go`. Removal tests: `TestHelperServerGitRepository`, `TestHelperServerPathOfARequest`, `TestHelperServerGitRefusalsAreBounded` and `TestStepGitCredentialInvalid` fail without their check. Denial entry: `TestToolStepReportsGitRefusals` reads the refusals in the step end, and task 2.3 reads the entry.
- [x] 3.3 SECURITY. `ForgeGitConfig` in `pkg/launcher/credentials.go`. Removal test: `TestForgeGitConfig` fails without the check of the host. Denial entry: none; the function returns an error to its caller and gets no request.

## 4. The whole

- [x] 4.1 E2E: `TestLauncherGitHelperRepository` in `e2e/launcher_git_helper_test.go` runs real git, the launcher binary and the server with two repositories on the fake Git host. `e2e/githost.go` gets a fake with the real time. Check: the test passes on SQLite and PostgreSQL.
- [x] 4.2 Docs: `docs/reference/runner-api.md`, `docs/reference/launcher.md` and `docs/guides/runner-pools.md`. Check: `make docs-lint` passes.
- [x] 4.3 Confirm `make check`. Check: zero findings. Confirmed by: CI.
