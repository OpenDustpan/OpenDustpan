## 1. The plan in the assignment

- [x] 1.1 Fill `Assignment.Plan` of an apply phase in the session exchange (`internal/api/runnerapi/session.go`). Check: `TestAssignmentNamesThePlanToApply` passes on SQLite and PostgreSQL.
- [x] 1.2 Give no plan to a phase that is not an apply phase, also when an earlier phase stored one. Check: `TestAssignmentPlanOnlyForAnApplyPhase`; it fails when the kind check is removed.
- [x] 1.3 State the field in `docs/reference/runner-api.md`. Check: `make docs-lint`.
