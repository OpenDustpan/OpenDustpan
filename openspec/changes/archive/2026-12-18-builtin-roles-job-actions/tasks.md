## 1. Tests

- [x] 1.1 Add `TestJobActionsInBuiltInRoles` and `TestJobStartActionsGrantableInCustomRole` in `pkg/access/planner_role_test.go`. Check: both fail on main.
- [x] 1.2 Update the tests that pinned the old role sets: `pkg/access/run_plan_roles_test.go`, `pkg/access/job_family_test.go`, the unclassified table and the redact test in `pkg/access/access_test.go`. Check: `go test ./pkg/access/`.

## 2. Code

- [x] 2.1 Classify the four actions in the family table of `pkg/access/access.go`. Check: `TestEveryCoreActionIsClassifiedOrListed` passes.
- [x] 2.2 Make the built-in roles the chain of ADR 373 decision 1 in `pkg/access/roles.go`. Check: 1.1 passes.

## 3. Docs and checks

- [x] 3.1 Update the role table of `docs/guides/roles-and-grants.md`. Check: `make docs-lint`.
- [x] 3.2 Run the checks of the pull request and paste their output in the pull request body.
