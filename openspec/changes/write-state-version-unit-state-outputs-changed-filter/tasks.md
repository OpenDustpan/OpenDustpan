## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

Tasks 1.2 and 2.1 remain open. The store tests cover version identity and refusals only. Run them with `go test -timeout 60m ./internal/store/sqlite ./internal/store/postgres -run TestOutputVersion`.

- [ ] Bind the final Pulumi version to the checkpoint of the same update and its kind. An update can end without a new checkpoint.
- [ ] Establish the OpenTofu apply rule for commands the backend cannot distinguish. A release can finalize the last of several writes.
- [ ] Supply verified root outputs and secret marks for that exact version at publication. Keep absent documents and sealed bytes without a verified projection unknown.

## 1. Failing tests first

- [ ] 1.1 Add a failing dispatcher test in NEW file pkg/trigger/upstream_outputs_changed_test.go: unchanged outputs skip, changed outputs start, missing prior starts, mixed when values, retry replays the same pair. It drives Dispatcher.Upstream in process. BLOCKED by no route: the test calls the port with no credential. Check: `go test ./pkg/trigger/... -run TestUpstreamOutputsChangedSkipsWhenDigestMatches` fails on main.
- [ ] 1.2 Add a failing store test in NEW file internal/store/sqlite/unit_state_outputs_digest_test.go and the same test in NEW file internal/store/postgres/unit_state_outputs_digest_test.go (publishUnitState is in both dialects): publishUnitState stores the digest and no output value for both tool shapes, with the secret-mark flip case. In process; no route or credential. Check: `go test -timeout 60m ./internal/store/... -run TestPublishUnitStateStoresRootOutputsDigest` fails on main.
- [ ] 1.3 Add a failing trigger save test in NEW file internal/servertest/trigger_when_test.go through `PUT /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}` with a personal access token: unknown when refused, default applied, change reads back. The task adds the NEW top-level test `TestSaveTriggerWhenValue` in a `_test.go` file of `pkg/trigger`, so that the Check runs it. Check: `go test ./pkg/trigger/... -run TestSaveTriggerWhenValue` fails on main.

## 2. Build

- [ ] 2.0 Add the digest type and its compare as a pure package, with tests for both tool shapes, the key separation and hostile documents. Check: its tests pass, and fail when the namespace, the unit or the key leaves the input.
- [ ] 2.0a Check with the real Pulumi CLI that an update keeps the ciphertext of an unchanged secret output. Check: an e2e step compares the stored ciphertext of two updates, and the design gives its result.
- [ ] 2.1 Write the digest in publishUnitState (internal/store/sqlite/unit_state.go:97) and compare in Dispatcher.Upstream (pkg/trigger/ports.go) against the immediate prior digest. BLOCKED by no route: both run in process on the store and the dispatcher, with no credential. The baseline of each dialect holds the new column. Add the new column to the backup column list of each dialect, in internal/store/sqlite/backup_columns.go and internal/store/postgres/backup.go, because a backup holds every column. Check: `go test -timeout 60m ./pkg/trigger/... ./internal/store/...` passes.
- [ ] 2.2 Add when outputs-changed to trigger create and replace with validation in NEW file internal/servertest/trigger_when_test.go (test) and in the trigger validation of pkg/trigger/ports.go. Name the route declaration file and its adapter file in design.md before the edit. Check: `PUT /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}` with a personal access token and when outputs-changed returns 200.

## 3. Side effects (computed from main)

- [ ] 3.1 Set the round-trip budgets of each request flow that the change adds or changes, in `internal/servertest/roundtrips_conflict_test.go`, `internal/servertest/roundtrips_model_test.go`, `internal/servertest/roundtrips_test.go`. Check: the named files change in the same pull request
- [x] 3.2 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [ ] 4.1 Add an e2e step in NEW file e2e/trigger_outputs_changed_test.go with real CLI binaries: apply A twice, once with a changed output, then read `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` with a personal access token. Check: `make e2e` runs the step over TLS on SQLite and PostgreSQL and shows one follower plan only after the changed output.
- [ ] 4.2 Add the docs page for the when field in NEW file docs/guides/trigger-when-outputs-changed.md. Check: `make docs-lint` passes and the triggers page documents when outputs-changed.
- [ ] 4.3 Agent pre-run (human run-through in person-steps (write-state-version-unit-state-outputs-changed-filter 4.3)): Run the usability check of the path. Check: Developer follows the docs page alone and names the one command that explains a skipped start. Record the transcript in the pull request body.
- [ ] 4.4 Run the full check. The route `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` keeps its action, tested with a personal access token. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
