## 1. Failing tests

- [x] 1.1 Conformance cases in `pkg/jobproxy/jobproxytest/join.go`: a unit set and a namespace set that cannot be joined return `ErrScopeConflict`, change nothing and append no entry; sets of another namespace are not joined; `ListUnits` order and invalid name.
- [x] 1.2 Service tests in `internal/jobproxysvc/join_test.go` with a store that runs no join check: the save refuses each conflict, fails closed on a read error and on a stored set that does not parse; `Joined` and `Rendered` refuse stored sets that cannot be joined.
- [x] 1.3 Handler test in `internal/api/server/proxyrules_join_test.go`: 422 that names the rule, nothing saved, one denied audit entry.

## 2. Implementation

- [x] 2.1 `rulestore.ErrScopeConflict`, `rulestore.CheckJoin` and `RuleStore.ListUnits`.
- [x] 2.2 SQLite and PostgreSQL: query `ListUnitProxyRuleSets`, `ListUnits`, and the join check in the transaction of `Put`.
- [x] 2.3 `jobproxysvc`: the join check in `Put`, `jobproxy.Join` in `Joined`, `ErrNotJoinable`.
- [x] 2.4 Handler: the denied entry of a scope conflict.
- [x] 2.5 Guide `docs/guides/job-proxy-rules.md` and the spec.

## 3. Check

- [x] 3.1 Each guard fails a test when removed (store check, service check, `Joined` join, handler entry).
- [x] 3.2 `make test-changed` passes.
