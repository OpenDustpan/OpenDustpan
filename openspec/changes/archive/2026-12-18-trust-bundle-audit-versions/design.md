## Context

`trustrulestore.PlanBundle` decides the new version, the active version and the retired versions in the transaction of a bundle write. The service built the audit entry before the transaction, so it could not name them.

## Decision

`trustrulestore.PlanChanges(stored, plan)` and `trustrulestore.DeleteChanges(version)` build the changes from the plan. Both dialects append them to the entry inside the transaction, before the audited transaction appends the entry. The shared helper keeps both dialects on one rule.

## Contract

```go
// internal/store/trustrulestore
const (
	ChangeVersion = "version"
	ChangeActive  = "active"
	ChangeRetired = "retired"
)
func PlanChanges(stored BundleRow, plan BundlePlan) []audit.Change
func DeleteChanges(version int64) []audit.Change
```

No port, endpoint or schema change.
