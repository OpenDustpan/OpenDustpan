## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing e2e tests first

- [ ] 1.1 Add failing e2e tests that drive ANY /api/runners/{}/pools with an access token and ANY /runner/v1 join with a join token, and list each route in e2e ServedRoutes (e2e/coverage.go:42). Write the tests in NEW file e2e/runner_real_test.go. Check: `TestRunnerE2EPoolJoinTokenList` fails on main because no e2e step drives the pool routes.
- [ ] 1.2 Add failing e2e tests that drive ANY /runner/v1 poll and claim with a runner key and ANY /api/runners/{}/runners/{}/drain and ANY /api/runners/{}/runners/{}/retire with an access token. Write the tests in NEW file e2e/runner_real_flow_test.go. Check: `TestRunnerE2EPlanApplyCancelDrainRetire` fails on main because no real runner claims the jobs.

## 2. Wiring and routes

- [x] 2.1 Check the access token routes through the management handler in `internal/api/runnerapi/flow_test.go`. The declarations are in `internal/api/runnerpools/routes.go`. The paths start with `/api/dustpan/v1/namespaces/{namespace}`. Check read and manage actions on that namespace, refusals and stored effects. With the same Idempotency-Key, POST to `runner-pools` twice with the same name returns 201 then 409. POST to `runners/{runner}/retire` twice returns 204 twice with one retirement. Neither route reports a replay.
- [ ] 2.1a Reconcile the design's replay requirement for drain and retire with the management routes. They ignore Idempotency-Key. A second retirement leaves the row unchanged. This does not establish key-based replay.
- [ ] 2.2 Confirm this part changes no path and follows the pool-route-move dependency for prefix lists and maintenance gate. Check: `rg -n poolsPath internal/api/runnerapi` shows this part changes no path and follows the dependency for prefix lists.

## 3. Side effects (computed from main)

- [x] 3.1 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [ ] 4.1 Run the full real-runner flow with plan, apply, cancel, drain, retire and no retry mask through ANY /runner/v1 with a runner key and drain and retire with an access token. Check: `make e2e` passes on SQLite and PostgreSQL over TLS against the real binary through ANY /runner/v1 with a runner key and ANY /api/runners/{}/pools with an access token.
- [ ] 4.2 Add the operator docs page for pool setup, join, drain and retire in NEW file docs/guides/runner-pools.md. Check: Docs page commands run as written in a clean installation. Confirmed by: CI (an e2e step in the NEW file e2e/add_e2e_step_runs_real_runner_docs_test.go runs each command of the docs page against the e2e test server). `make docs-lint` passes on each edited guide.
- [ ] 4.3 Run usability check, route test, e2e step against ANY /runner/v1 with a runner key and full check gate. Check: `make check` reports zero findings after the e2e step against ANY /runner/v1 with a runner key and ANY /api/runners/{}/pools with an access token. Confirmed by: CI (the agent runs the fast checks only).

## 5. Runner credentials on the current routes

- [x] 5.1 Exercise a signed join with a revoked token and verify no runner was added. Join with a fresh token, verify the runner ID and drain state, retire it, then check that the signed production loop stops with ErrRetired on SQLite and PostgreSQL.
- [ ] 5.2 Reconcile the proposed 404 with the current 401 token-used for a revoked join token. The production loop test does not run the sandboxed launcher, exercise retirement during a claim or verify idempotency replay.
