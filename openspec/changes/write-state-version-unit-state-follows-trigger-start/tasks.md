## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [x] 1.1 Verify final and duplicate events, an older final version and a newer commit during the first or second saver check. Both interleavings started stale plans before the fix.
- [x] 1.2 Test missing, deleted, disabled, recreated and revoked savers in `pkg/outputshare/outputsharetest` with `TestCurrentOutputSaver`. The reader tests also check changes during a pinned read. Before the fix, a manual job with no saver check received an allowed decision and a success audit entry.
- [x] 1.3 Add the failing tests `TestFollowsFireRefusedWithoutRunnerPool` and `dispatcher: upstream without a runner pool starts no job, and the refusal is audited` in internal/api/triggers/handler_test.go and pkg/trigger/triggertest/upstream_pool.go for the requirements of a missing runner pool: the 409 answer with `runner.pool-required` and its errorArgs, and no write. The due test reads the audit entry with the code. The suite cases run through `TestConformance` in pkg/trigger/triggertest/mem_test.go and `TestTriggerConformance` in internal/store/sqlite/triggers_test.go and internal/store/postgres/triggers_test.go. Check: `go test ./pkg/trigger/triggertest/ ./internal/store/sqlite/ -run 'TestConformance|TestTriggerConformance' -timeout 60m` fails on main.
- [x] 1.4 Add the failing test `TestManagerFireWithoutRunnerPoolKeepsTheDenial` in pkg/trigger/manager_test.go, next to `TestManagerFire`. The authorization check of the fire request runs in the service (`Manager.Fire` in pkg/trigger/manager.go), not in the store, so this row is a service row. One row: a caller without the action, in a namespace with no runner pool, gets the existing denial (403 or 404), never 409, and no job starts. A mutant that moves the pool check before the authorization check fails that row. Check: `go test ./pkg/trigger/ -run TestManagerFireWithoutRunnerPoolKeepsTheDenial` fails on main.

## 2. Implementation

- [ ] 2.1 Implement Dispatcher.Upstream with per-trigger error capture in pkg/trigger/dispatcher.go:110 (func (d *dispatcher) Upstream). Check: go test ./pkg/trigger/... passes; the acceptance path is the route POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}/fire called with a personal access token
- [ ] 2.2 Send the upstream event when OpenTofu writes a final state version in pkg/dustpan/triggers_versions.go (NEW). Check: go test -timeout 60m ./pkg/store/... ./pkg/dustpan/... passes
- [x] 2.3 Publish declared follower dependencies through pkg/trigger/edges.go and the built-in graph readers. Refuse normal stack deletes and count dependents on forced deletes. Check: go test ./internal/graph/... ./pkg/graph ./pkg/trigger and TestConformance/declared_followers on SQLite and PostgreSQL.
- [ ] 2.3.1 Connect the inventory dependents route to the graph with caller access and unit facts. Check that the route counts hidden followers without returning their names and that the stack conflict names only readable followers.
- [ ] 2.3.2 Implement workspace safe-delete on the TFE-compatible API. Check that both safe-delete routes refuse a declared follower with 409 and no names, and that DELETE stays forced. Cover the CLI paths in the end-to-end suite.
- [ ] 2.4 Verify the complete path from a follows job to a source output read. The job already stores `TriggerRef`. The shared reader now checks the current saver and stable ID at each read. A manual fire also needs the caller's grant. The reader refuses attachment references before it selects a saver.
  - [x] Verify the server wiring. `TestJobReadsCheckTriggers` in pkg/dustpan proves the saver check over SQLite. A trigger store without principal records or an authorizer is a start error.
  - [x] Verify the credentials refusal for an automatic follows plan on SQLite and PostgreSQL. `TestSessionCredentialsFollows` in internal/api/runnerapi starts the plan through `Dispatcher.Upstream` and claims it through the runner protocol. The namespace service principal has no principal record. The job has an empty `StartedByID`. The credentials route returns 404 and records one `starter-gone` denial before a starter lookup or token issue. A manual start with stored grants gets a token that authenticates for its job and unit.
  - [ ] Verify a source output read with a claim-bound token of an automatic follows job. This needs a supported way to bind the namespace service identity to a token. The issuer requires a stored starter ID, and the namespace service acts only with the server credential. Verify refusal after the saver loses access or changes identity at read time. The start checks do not prove these read checks.
  - [ ] Verify attachment authority when the profile block has a read path. Keep attachment reads separate from saver grants.
- [ ] 2.5 Close the remaining interval between the final version check and job creation. The current Starter port cannot compare the expected source version in the same transaction that creates the job. Verify a concurrent final write at that boundary on both stores. Until then, the remaining window runs from the return of the last LastFinal read to the StartPlan commit, and only ctx limits it. The worst result is one extra plan whose idempotency key carries the old version. The event of the newer version still starts its own plans.

## 3. Side effects (computed from main)

- [ ] 3.1 Set the round-trip budgets of each request flow that the change adds or changes, in `internal/servertest/roundtrips_conflict_test.go`, `internal/servertest/roundtrips_model_test.go`, `internal/servertest/roundtrips_test.go`. Check: the named files change in the same pull request
- [x] 3.2 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [ ] 4.1 Check authorization actions on the trigger routes Check: route test passes; make check reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
- [ ] 4.2 Add e2e step against the real CLI in the NEW file e2e/follows_trigger_test.go, with route POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers and a personal access token. Check: e2e with real OpenTofu: POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers with a personal access token, run tofu apply on workspace A, then GET the trigger shows one plan job of workspace B; a repeat event starts nothing.
- [ ] 4.3 Write the user docs page in the NEW file docs/guides/follows-triggers.md. Check: make docs-lint passes
- [ ] 4.4 Agent pre-run (human run-through in person-steps (write-state-version-unit-state-follows-trigger-start 4.4)): Run the usability check Check: persona completes the path from the docs page alone; each error names one command. Record the transcript in the pull request body.
