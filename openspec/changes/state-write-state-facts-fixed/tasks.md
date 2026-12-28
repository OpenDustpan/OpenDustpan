## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [x] 1.1 Test state.resources and state.removed. Main has them: `TestStateFactsAreFilledFromTheStateChange` and `TestStateWriteFactsOfAnUnlockedWrite` in pkg/gate. Check: `go test ./pkg/gate/ -run 'StateFacts|StateWriteFacts'` passes
- [x] 1.2 Test the client-encrypted exception in pkg/gate/statewrite_test.go. TestStateWriteEncryptedBodyContinues checks the warning and a denial on availability. The case with a false encryption claim failed on main.
- [ ] 1.3 Add failing tests for records and fixed controls in pkg/gate/statewrite_test.go. Check: TestStateWriteRecordInStepTransaction fails on main
- [x] 1.4a Test the limits on every route. Check: `go test ./pkg/dustpan -run TestAccessLimitsHoldOnEveryRoute` passes
- [ ] 1.4 Add failing tests for the note of an approval default in pkg/gate/service_test.go

## 2. Implementation

- [x] 2.5 SECURITY. Make the state.write guard in pkg/gate/statewrite.go refuse the write when an enforce gate needs state facts and the facts are unavailable for a reason other than a client-encrypted body. Check: `go test ./pkg/gate/...` passes

- [ ] 2.5a Check new state producers before they supply facts. Only the TFE restore supplies a StateChange today. A nil change gives no evidence of a failed read. Preserve the rules for operations with no comparison.
- [ ] 2.5b Verify dependency reports for any additional policy engine. Only the linked Cedar adapter reports which gates can run without state contents. If this information is missing after a read failure, the guard refuses the write.

- [ ] 2.1 Fill facts, write records and list fixed controls in pkg/gate/statewrite.go:284 and pkg/gate/statechange.go:28. Check: `go test ./pkg/gate/...` passes
- [x] 2.2a Evaluate the access limits for a unit, a namespace, a collection, a profile, a principal and the installation in `CheckAccess` (pkg/gate/access.go). Check: `go test ./pkg/gate -run "TestAccessLimitsOfObjects|TestObjectChain"` passes
- [x] 2.2 Make LimitedAuthorizer the last authorizer of the server for every route (`limitedChain` in pkg/dustpan/stateguard.go). Check: `go test ./pkg/dustpan -run "TestAccessLimitsHoldOnEveryRoute|TestBreakGlassSessionIsOutsideTheAccessLimits"` passes
- [x] 2.2b Refuse a principal that a limit cannot name, with the code gate.limit-principal and a decision record. Check: `go test ./pkg/gate -run "TestLimitRefusesAPrincipalThatItCannotName"` passes
- [ ] 2.2c Filter the lists by the access limits. ListObjects of LimitedAuthorizer gives the scope of the grants today.
- [x] 2.2d SECURITY. Refuse at save an access limit that leaves no person who can manage the gates of its scope (pkg/gate/lockout.go, pkg/access/holders.go, pkg/dustpan/gatemanagers.go). Check: `go test ./pkg/gate -run "TestPutAccessLimit"` `go test ./internal/store/sqlite -run TestGateConformance` and `go test ./pkg/dustpan -run "GateManagers|AccessLimitSave"` pass
- [ ] 2.3 E2e step with the real tofu CLI: store a gate that denies, run tofu apply with a personal access token against the TFE-compatible route POST /api/v2/workspaces/{id}/state-versions. The step expects the refusal with the record ID. The Pulumi step is BLOCKED by the exact route name of the update start in internal/api/pulumi, which the author checks in the route table. Check: `make e2e` state.write slice passes.
- [ ] 2.4 Document facts, records and limits, and that an approval default does not cover a direct write, in docs/guides/state-write-gates.md and docs/guides/approval-rules.md. Check: `make docs-lint` passes

## 1b. Hostile tests

- [x] 1.5 SECURITY. Add a hostile test in the existing file pkg/gate/statewrite_test.go. TestStateWriteEnforceRefusesWhenFactsUnavailable sends an unreadable body straight to the guard with an enforce gate that needs state facts. The guard SHALL refuse the write. Check: TestStateWriteEnforceRefusesWhenFactsUnavailable passes

## 3. Definition of done

- [ ] 3.1 Check wiring, route actions and docs page. Run the usability check from the docs page alone with the real tofu CLI and a personal access token. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only).
