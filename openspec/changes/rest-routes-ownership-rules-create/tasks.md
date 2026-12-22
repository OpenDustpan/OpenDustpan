## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [x] 1.1 Domain tests of the weakens function in the NEW file pkg/gate/weakens_test.go. Check: `go test ./pkg/gate/... -run TestOwnershipWeaken -count=1` shows each direction.
- [x] 1.2 Route tests in the NEW file internal/api/server/gate_ownership_test.go for list, read, put and delete, ETag, 409 on a stale match, 428 on a missing one and 403 mfa.fresh-step-required with an access token. Check: `go test ./internal/api/server -run TestOwnershipRuleRoutes -count=1`.

- [x] 1.3 SECURITY. Hostile tests of the save of `when` entries, at the handler in internal/api/server/gate_ownership_test.go, at the service in the NEW file pkg/gate/config_ownership_test.go and at the store in the conformance case `ownership-rule-fields-must-be-valid`. Check: `go test ./pkg/gate/... ./internal/api/server -run 'Ownership|GateConformance' -count=1`.

## 2. Build

- [x] 2.1 Add the weakens function in the NEW file pkg/gate/weakens.go. An undecidable comparison fails closed. Check: `go test ./pkg/gate/... -count=1` passes.
- [x] 2.1b SECURITY. Add the entry check in pkg/gate/ownership.go and the checks of the fresh authentication in the service in pkg/gate/config_ownership.go, with the audit entries. Check: `go test ./pkg/gate/... -run TestOwnershipEntries -count=1` passes.
- [x] 2.2 Add the ownership rule routes in the NEW file internal/api/server/gate_ownership.go, in the route table of the gate objects, with the actions namespace:read-gates and namespace:manage-gates, and the installation actions at the installation. Check: the route test passes.
- [x] 2.2b Page the list with `pageSize` and `pageToken` in the NEW file internal/api/server/gate_ownership_page.go (ADR 210 decision 10). Check: `go test ./internal/api/server -run TestOwnershipRulePage -count=1` passes.
- [x] 2.3 Confirm that the approval rule and approval default routes refuse each write with an access token when `freshAuthEnabled` is on. Check: `go test ./internal/api/server -run TestGateConfigRefusesAccessTokenWrites -count=1` passes.
- [x] 2.4 Publish the routes in the API description in internal/api/apidesc/openapi.json (generated; never edit by hand). Check: `make clients-check` passes.
- [x] 2.5 Document the routes and the writes that an access token can make in docs/reference/gate-config-api.md. The page says that an access token can create a rule in `enforce` mode, and that such a rule can block each merge of the units that it covers. Check: `make docs-lint` passes.
- [x] 2.6 Take the `Idempotency-Key` header on put and delete (ADR 210 decision 6). The store of the gate objects keeps the answer in the transaction of the write. No other route of the gate configuration takes the header yet. Check: route tests for a replay, a reused key with another body, the same key of another principal, and a replay after the caller lost the action. The conformance suite of the gate objects covers a stored answer, a refused write and a lost record.
- [ ] 2.7 BLOCKED: the package `reviewrequest` defines the four review modes, but main stores no review mode of a unit or a scope. Refuse the save of a rule at a scope that has review mode 4 below it (ADR 299 decision 2). Check: a service test names each scope with mode 4.

## 3. Side effects (computed from main)

- [x] 3.1 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`). Check: `make clients-check`.

## 4. Definition of done

- [x] 4.1 E2E step in the NEW file e2e/ownership_rule_routes_test.go that drives each route at each scope level over TLS against the real server, with an access token and as a person with a fresh sign-in. Check: `make e2e E2E_FOCUS=TestOwnershipRuleRoutes`.
- [ ] 4.2 Run the full check with race, lint and conformance suites, and confirm a person completes the user path from the docs page alone. Check: `make check` reports zero findings with no new exclusion. Confirmed by: CI (an e2e step in the NEW file e2e/rest_routes_ownership_rules_create_docs_test.go runs each command of the docs page against the e2e test server). Confirmed by: CI (the agent runs the fast checks only).
