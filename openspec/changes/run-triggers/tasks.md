## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. failing tests first

- [ ] 1.1 Add failing domain tests for plan-only start, cycle path and limits in pkg/trigger/plan_only_test.go (NEW). Check: go test ./pkg/trigger/... -run TestTriggerPlanOnly -count=1
- [ ] 1.2 Add failing route tests for declared actions, audit entries and parallel saves by extending the existing file internal/api/triggers/routes_test.go. Check: go test ./internal/api/triggers/... -run TestTriggerRoutes -count=1
- [ ] 1.3 Add a failing e2e step in e2e/triggers_test.go that creates a trigger with POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers and fires it with POST .../triggers/{trigger_id}/fire, both with an access token of a person, then reads the plan job. BLOCKED by the runners change for the job run. Check: go test -tags e2e ./e2e -run TestTriggers -count=1.
- [ ] 1.4 SECURITY. Add failing test `TestNoHardCodedGrantLeft` in the existing package `pkg/access` (new file `pkg/access/no_hard_coded_grant_test.go`): the authorizer has no rule in code that grants an action to a subject. Check: `TestNoHardCodedGrantLeft` (NEW symbol, not on main) fails on main because `pkg/access/authorizer.go:119` decides a subject in code. Removal test: the same test fails when a fixture rule that grants an action to a subject is added to the chain. Denial-entry test: `TestNoHardCodedGrantDenialEntry` (NEW) in the same file: a subject with no stored grant is denied and the denial writes one audit entry that names the missing grant.
- [ ] 1.5 Add the failing tests `TestTriggerRefusedWithoutRunnerPool` and `TestTriggerStartWithoutRunnerPoolStartsNoJob` in pkg/trigger/runner_pool_test.go for the requirements of a missing runner pool: the 409 answer with `runner.pool-required` and its errorArgs, and no write. The due test reads the audit entry with the code. One row: a caller without the action, in a namespace with no runner pool, gets the existing denial (403 or 404), never 409. A mutant that moves the pool check before the authorization check fails that row. Check: `go test ./pkg/trigger/... -run 'TestTriggerRefusedWithoutRunnerPool|TestTriggerStartWithoutRunnerPoolStartsNoJob'` fails on main.

## 2. build

- [ ] 2.0 SECURITY. Remove the namespace service principal (ADR 370 decision 1) together with the run-as principal that replaces it: `pkg/identity/namespace_service.go`, `pkg/principal/namespace_service_guard.go`, `pkg/principal/namespace_service_guard_test.go`, `authorizeNamespaceService`, `NamespaceServiceRule`, the guard, the checks in `pkg/trigger` and `pkg/job`, and the glossary term. Also remove the rule from the authorizer chain in `pkg/dustpan/dustpan.go` (the `identity.NamespaceServiceRule` line and the `principal.RefuseNamespaceServiceSubjects` line), from the expected call lists in `pkg/dustpan/authchain_internal_test.go`, and from the chain text in `docs/agents/dustpan-areas.md`. Check: `rg -n 'NamespaceService|namespace-service' pkg internal --type go` gives no line; `TestNoHardCodedGrantLeft` passes. Removal test: `TestNamespaceServiceSubjectDenied` (NEW) in the NEW file `pkg/principal/namespace_service_removed_test.go`: a request from a subject of the old service principal gets a denial, and the test fails when a rule that allows it comes back. Denial-entry test: `TestNamespaceServiceSubjectDenialEntry` (NEW) in the same file: that denial writes one audit entry.
- [ ] 2.1 Implement plan-only starter, cycle check and limits in pkg/trigger/service.go (NEW). Check: go test ./pkg/trigger/... -count=1
- [ ] 2.2 Wire routes with declared actions and audit entries. Edit the route declaration file internal/api/triggers/routes.go and the adapter file internal/api/triggers/serve.go. Check: go test ./internal/api/triggers/... -count=1
- [ ] 2.3 Extend the run triggers guide. Its commands use GET and POST on /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers with an access token of a person. The task adds the NEW top-level test `TestTriggersGuide` in a `_test.go` file of `e2e`, so that the Check runs it. Check: go test -tags e2e ./e2e -run TestTriggersGuide -count=1 runs each command of docs/guides/run-triggers.md as written. `make docs-lint` passes on each edited guide.

## 3. Side effects (computed from main)

- [ ] 3.1 Set the round-trip budgets of each request flow that the change adds or changes, in `internal/servertest/roundtrips_conflict_test.go`, `internal/servertest/roundtrips_model_test.go`, `internal/servertest/roundtrips_test.go`. Check: the named files change in the same pull request

## 4. definition of done

- [ ] 4.1 Confirm the route wiring. Check: GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers with an access token of a person returns 200
- [ ] 4.2 Confirm the e2e step: POST .../triggers/{trigger_id}/fire with an access token of a person starts a plan job on the real server. BLOCKED by the runners change for the job run. Check: make e2e E2E_RUN=triggers passes on SQLite and PostgreSQL.
- [ ] 4.3 Confirm the docs page usability check. Check: docs page command runs as written.
- [ ] 4.4 Confirm make check. Check: make check reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
