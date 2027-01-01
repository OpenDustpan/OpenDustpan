## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing e2e tests first

- [x] 1.1 Check the operator lists on SQLite and PostgreSQL in `e2e/runner_real_test.go`. `TestRunnerE2EPoolJoinTokenList` uses the token of the bootstrap administrator to list pools at `GET /api/dustpan/v1/namespaces/{namespace}/runner-pools` and to list `/{pool}/join-tokens` and `/{pool}/runners` under that path. It checks scope, token redaction and membership before and after a signed `POST /runner/v1/join` with a join token. A wrong pool returns 400 and reuse returns 401. Neither refusal changes the listed tokens or membership.
- [x] 1.1a #5692 added the routes to `e2e.ServedRoutes` through `e2e/coverage_runner.go`. `TestServedRoutesIncludeRunnerManagementAndJoin` checks that each of the 11 management routes and `POST /runner/v1/join` occurs once and has an allowlist entry. It rejects all other routes under `/runner/v1/` in this inventory.
- [ ] 1.2 Start with a failing e2e test `TestRunnerE2EPlanApplyCancelDrainRetire` in `e2e/runner_real_flow_test.go`. Poll and claim work with a runner key under `/runner/v1`. Use an access token to POST to `/api/dustpan/v1/namespaces/{namespace}/runners/{runner}/drain` and its sibling `retire`. Test drain during a plan separately from retirement during a claim.
  - `TestRunnerProgramCancelDrainRetire` uses the external runner and OpenTofu. It cancels one plan, drains during the next plan, waits for the process to exit and retires the runner. `TestMachineRunnerCancelDrainRetire` checks the same steps with the production loop in process. It cannot verify the external sandbox. The live-claim retirement test in 5.2 still uses a signed fixture. Apply and retirement during a claim with the external runner remain open.

## 2. Wiring and routes

- [x] 2.1 Check the access token routes through the management handler in `internal/api/runnerapi/flow_test.go`. The declarations are in `internal/api/runnerpools/routes.go`. The paths start with `/api/dustpan/v1/namespaces/{namespace}`. Check read and manage actions on that namespace, refusals and stored effects. With the same Idempotency-Key, POST to `runner-pools` twice with the same name returns 201 then 409. POST to `runners/{runner}/retire` twice returns 204 twice with one retirement. The create route reports no replay. The retire route reports a replay for a repeated key (task 2.1a).
- [x] 2.1a Check stored drain and retire responses in `e2e/runner_control_replay_test.go`. Repeat each action with its original key after retirement and, in binary mode, a server restart. Expect an empty 204 with `Idempotent-Replayed: true`. Remove management access while keeping read access and expect 403 without replay for both keys under ADR 210 decision 6.
- [x] 2.2 Verified the paths in `internal/api/runnerpools/routes.go` against `runnerAPIPrefix`, `internal/reducingroute` and `e2e.ServedRoutes`. Management stays under `/api/dustpan/v1/namespaces/{namespace}`. On SQLite, `TestRunnerManagementInMaintenanceMode` returned 204 for POST retire and revoke, 200 for the lists of pools, runners and join tokens, and 503 for the other six management routes. A malformed `POST /runner/v1/join` returned 503 with the runner protocol code `unavailable`. No path changed.

## 3. Side effects (computed from main)

- [x] 3.1 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [ ] 4.1 Run `make e2e` against the real binary on SQLite and PostgreSQL over TLS. Check plan, apply, cancel, drain and retire without a retry mask. Use the runner key for protocol calls after join and the access token for management.
  - For the OpenTofu plan flow, set `DUSTPAN_TEST_RUNNER_BIN` to the absolute path of `dustpan-runner` and `DUSTPAN_TEST_RUNNER_REQUIRED=1`. Run `E2E_SERVER=binary E2E_DATABASES=sqlite,postgres go test -tags=e2e -race ./e2e -run '^TestRunnerProgramCancelDrainRetire$' -count=1` with `DUSTPAN_TEST_POSTGRES_URL` set. A host that cannot mount proc in the process sandbox fails before join.
- [ ] 4.2 Add the operator docs page for pool setup, join, drain and retire in NEW file docs/guides/runner-pools.md. Check: Docs page commands run as written in a clean installation. Confirmed by: CI (an e2e step in the NEW file e2e/add_e2e_step_runs_real_runner_docs_test.go runs each command of the docs page against the e2e test server). `make docs-lint` passes on each edited guide.
- [ ] 4.3 Run the usability check, route test and real-runner flow from 4.1. Confirm in CI that `make check` reports zero findings. The agent runs the fast checks only.

## 5. Runner credentials on the current routes

- [x] 5.1 Exercise a signed join with a revoked token and verify no runner was added. Join with a fresh token, verify the runner ID and drain state, retire it, then check that the signed production loop stops with ErrRetired on SQLite and PostgreSQL.
- [x] 5.2 On SQLite and PostgreSQL, signed joins with revoked or used tokens return 401 `token-used`. An unknown token returns 404 `not-found`. Each refusal adds one server denial, no runner and no successful join. Retirement during a live plan returns 204. The transaction retains the retired runner, expires the claim and records one `runner-retired` change for the principal, namespace, pool and runner. The open session reports `retired`. A second runner takes the same plan before the original lease ends. The old key's heartbeat and the old session's renewal both return 403 `retired` after takeover. The replacement claim stays intact.
  - The signed fixtures exercise the server handlers in `TestRunnerRefusesRevokedJoinAndRetiredKey`, `TestRunnerE2EPoolJoinTokenList` and `TestRunnerRetireDuringPlan`. The in-process tests also read the stores. A local fault after the audit append rolled back retirement on both stores. Tasks 4.1 and 2.1a cover the binary flow and stored replay separately.
