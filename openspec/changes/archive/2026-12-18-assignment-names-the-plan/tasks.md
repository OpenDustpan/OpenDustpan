## 1. The plan in the assignment

- [x] 1.1 Fill `Assignment.Plan` of an apply phase in the session exchange (`internal/api/runnerapi/session.go`). Check: `TestAssignmentNamesThePlanToApply` passes on SQLite and PostgreSQL.
- [x] 1.2 Give no plan to a phase that is not an apply phase, also when an earlier phase stored one. Check: `TestAssignmentPlanOnlyForAnApplyPhase`; it fails when the kind check is removed.
- [x] 1.3 State the field in `docs/reference/runner-api.md`. Check: `make docs-lint`.

## 2. Fixes after the security review

- [x] 2.1 Take the plan of the plan phase right before the apply phase only, as the claimer and the dispatch do. Check: `TestAssignmentPlanOnlyForAnApplyPhase` fails when `planToApply` walks back again.
- [x] 2.2 Refuse a job that is not bound to the claim (job, namespace, operation). Check: `TestCheckPlanBindingRefusesAnotherJob`, `TestAssignmentRefusesAHostilePlan`, `TestPlanPartReadRefusesAHostilePlan`.
- [x] 2.3 Refuse a stored plan that is missing, redacted or not valid, with an audited denial. Check: `TestCheckStoredPlanRefusesAHostilePlan`, `TestAssignmentRefusesAHostilePlan`.
- [x] 2.4 State the checks and the refusals in `docs/reference/runner-api.md`. Check: `make docs-lint`.
