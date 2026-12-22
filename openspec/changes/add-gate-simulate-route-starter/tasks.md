## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add failing API tests in NEW file internal/api/gate_simulate_test.go for simulate per-record old and new outcomes with draft gates and approval rules. Check: TestSimulateDraftAgainstStoredRecords fails on main.
- [ ] 1.2 Add failing tests in NEW file internal/api/gate_simulate_skip_test.go for skipped records with no trace and no side effects, including a write side-effect draft and a schema-unknown record. Check: TestSimulateSkipsUnreadableChanges fails on main.
- [ ] 1.3 Add failing tests in NEW file pkg/gate/packs_test.go for pack list, pack install in evaluate mode, the refusal of enforce mode, an ID conflict, an install after a delete, and designed-against wording. Check: TestStarterPackInstallsEvaluateOnly fails on main.
- [ ] 1.4 Add failing tests in NEW file pkg/gate/simulate_test.go for one-snapshot replay with timeout and cancel, for 1,000-record refusal without truncation, and for two concurrent installs of one pack. Check: TestSimulateSnapshotTimeout and TestPackInstallRace fail on main.

## 2. Build

- [ ] 2.0a Add the action `namespace:simulate-gates` and give it to the built-in namespace administrator only. Check: a test of the built-in roles fails when another role holds it.
- [ ] 2.0b Store the stable IDs of the principal, its groups and the unit in the decision record. Check: a conformance test of the record store reads them back, and a record with none is skipped by a simulation.
- [ ] 2.0c Put a draft in the place of the live gate with its scope and ID, and list each replaced gate in the answer. Check: a test with a live deny and a draft allow gives allow and names the live gate.

- [ ] 2.1 Build the simulate route in NEW file internal/api/gate_simulate.go with its authorization action and record filter of decision point, time range and 1,000 limit. Check: POST /api/dustpan/v1/namespaces/{namespace}/gates/simulate with namespace:simulate-gates returns stored and new results with no writes.
- [ ] 2.2 Ship starter packs in NEW file pkg/gate/packs.go as versioned data with list, atomic install and pack tests. Check: GET packs with namespace:read-gates and `POST /api/dustpan/v1/namespaces/{namespace}/gate-packs/{id}/install` with namespace:manage-gates; pack install makes only evaluate mode gates with test files run by gate.RunTestFile.
- [ ] 2.3 Write the docs page in NEW file docs/gates-simulate.md in the same pull request. Check: Docs page for simulate and starter packs passes make docs-lint.

## 3. Side effects (computed from main)

- [x] 3.1 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.

## 4. Definition of done

- [ ] 4.1 Wire the routes with their authorization actions. Check: Route declares its authorization actions and passes the route test.
- [ ] 4.2 Add an e2e step in NEW file e2e/gate_simulate_test.go against the real server and the real directory with a personal access token, for the route POST /api/dustpan/v1/namespaces/{namespace}/gates/simulate and the pack install route. Check: e2e step posts drafts to POST /api/dustpan/v1/namespaces/{namespace}/gates/simulate and installs one pack with a personal access token against the real server.
- [ ] 4.3 Agent pre-run (human run-through in person-steps (add-gate-simulate-route-starter 4.3)): Run the usability check from the docs page. Check: Persona follows the docs page alone and each error names the one command that helps. Record the transcript in the pull request body.
- [ ] 4.4 Run make check with zero findings. Check: make check passes with zero findings. Confirmed by: CI (the agent runs the fast checks only).

## Starter pack install

- [x] Install a pack with `POST /api/dustpan/v1/namespaces/{namespace}/gate-packs/{id}/install` in `internal/api/server/gate_packs.go`. The action is namespace:manage-gates, with no fresh sign-in. The audit entry names the pack and its version. Check: `TestInstallGatePack` in `internal/api/server/gate_packs_test.go`.
- [x] Refuse an install that is not only an addition. Check: `TestInstallGatePackOnlyAdds` and `TestInstallGatePackAtTheSameTime` give 409 for an ID that exists. `TestInstallGatePackUnderAFinalGate` gives 409 for a final gate of the installation. `TestInstallGatePackRefusals` checks the grant, the namespace and the pack ID. `TestInstallGatePackWithASession` installs from a console session with an old sign-in.
- [x] Check the pack again before the write in `internal/gatepack/packs.go`. Check: `TestStarterPackRefusals` gives each changed pack to `GateAt` directly.
- [x] Document the install in `docs/reference/gate-config-api.md`, and install a pack with a personal token in `e2e/gate_packs_test.go`.

## Starter pack list only

- [x] Ship the change-plan example in `internal/gatepack/change_plan_v1.go` with its two offline cases. Check: `TestStarterPacks` in `internal/gatepack/packs_test.go` runs `gate.RunTestFile` with the linked engine. `TestStarterPackRefusals` and `TestRunTestFileRefusals` check the data and the expected matches.
- [x] Keep the pack and its test cases in `internal/gatepack/packs.go`. Check: `make sdk-surface` passes with the same baseline. The generated snapshot adds only `gate.RunTestFile` from `pkg/gate/packs.go`. `TestPackCopies` and `TestRunTestFileCopies` check independent lists and fact documents for the shipped cases.
- [x] Check the list on both stores in `e2e/gate_packs_test.go`. Check: `TestGatePackCatalog` uses the same personal token before and after grant removal. The list needs no stored gate or decision record.
- [x] Record the list as an API route that neither CLI calls in `e2e/coverage_gate.go`. Check: `TestGatePackCoverage` fails if the route has no entry for `TestGatePackCatalog`. The real server test still runs on both stores.
- [x] Check `internal/api/server/gate_packs.go`, `gate_config.go` and `operations.go`. Check: remove the read action and run `TestListGatePacks` in `internal/api/server/gate_packs_test.go`. It must fail. That test and `TestGatePackFailedAuthorization` check the denial entries.
- [x] Check the list example in `docs/reference/gate-config-api.md` with `make docs-lint`.
- [ ] The full change still needs the simulate action, the stable IDs in the record and the replay. The simulate action is namespace:simulate-gates (ADR 230). The gate configuration and decision record read changes are archived.
