## 1. Domain and stores

- [ ] 1.1 `outputshare.Selection`, `Decision.Select` and `Shared`. Removal tests: `TestSelection`, one row for each rule, and `TestDecisionSelect`, one row for each cell of the table in `design.md` and one for the zero selection. Check: `go test -run 'TestSelection|TestDecisionSelect' ./pkg/outputshare/`.
- [ ] 1.2 `outputsharetest` cases before the adapters: `Find` with two matches, `Replace` at an old version, a stale fence, a stored row that is not valid, a name in both lists. Check: the memory store passes the suite.
- [ ] 1.3 SQLite and PostgreSQL: the columns and the table in both baselines, `backup.Tables`, the portable spec, and the rule of a new unit. Check: the output sharing and the backup suites on both stores.

## 2. Service and API

- [ ] 2.1 `RuleService.Save` and `Replace`, with the names in the audit entry. Removal and denial entry test: `TestReplaceRuleAuthority`. Check: `go test -run 'TestReplaceRule|TestSaveRule' ./internal/outputsharesvc/`.
- [ ] 2.2 The checker takes the union of the rules, and the inventory route and the TFE-compatible routes write `Shared` only. Removal test: `TestJobReadsNamedOutputs`, one row for each route. The denied read keeps its entry: `TestJobReadNoRuleEntry`. Check: `go test -run TestJobRead ./internal/outputsharesvc/ ./internal/api/inventory/ ./internal/api/tfe/`.
- [ ] 2.3 `GET` and `PUT` on one rule, the states and the warnings. Removal test: `TestRuleOutputsHostile`. Check: `go test -run TestRule ./internal/api/inventory/`, and `make clients-check`.

## 3. The user path

- [ ] 3.1 The e2e step: a rule with a list, a job of the other tool that gets only this output, a change of the list, and a plain output that turns secret, on SQLite and PostgreSQL. Check: `go test -tags e2e -run TestSharingRuleOutputs ./e2e/`.
- [ ] 3.2 `docs/guides/output-sharing.md`: the two lists, the states, and that no secret value reaches a job yet. Check: `make docs-lint`, and the usability walk from the page alone.
- [ ] 3.3 `GLOSSARY.md`: the entry "Sharing rule" says that a rule can limit the outputs. Check: `make docs-lint`.
- [ ] 3.4 `make check` reports zero findings. Confirmed by: CI.
