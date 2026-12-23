## 1. Domain and stores

- [ ] 1.1 `outputshare.Selection` and `Decision.Shares`. Removal tests: `TestSelection`, one row for each rule, and `TestDecisionShares`, with the zero decision and a name that was not loaded. Check: `go test -run 'TestSelection|TestDecisionShares' ./pkg/outputshare/`.
- [x] 1.2 `outputsharetest` cases before the adapters: `Find` with two matches, `Replace` at an old version, a stale fence, a stored row that is not valid, a name in both lists. Check: both SQL stores pass the suite, and each new case fails when the store ignores its rule.
- [x] 1.3 SQLite and PostgreSQL: the columns and the table in both baselines, `backup.Tables`, the portable spec, and the rule of a new unit. Check: the output sharing and the backup suites on both stores.

## 2. Service and API

- [ ] 2.1 `RuleService.Save` and `Replace`, with the names in the audit entry. Removal and denial entry test: `TestReplaceRuleAuthority`. Check: `go test -run 'TestReplaceRule|TestSaveRule' ./internal/outputsharesvc/`.
- [ ] 2.2 The final check takes `Loaded` and the union of the rules, and writes the names and the rules that gave them. The inventory route and the two TFE-compatible outputs routes use the decision for a job of another unit. Removal tests: `TestJobReadsNamedOutputs`, one row for each route, each tool of the producer and each cell of the table in `design.md`, with an unshared secret and an unknown name that give one 404; `TestJobReadNarrowedRule`; `TestJobReadStateMoved`, with a new state during the load of a workspace, on the inventory route (409) and on the TFE-compatible routes (403), with no value and no allowed entry (`TestReaderPinsRunningOutputAndRechecksRule` keeps the pinned read of a stack); and `TestJobReadHostileName`. The reads of a principal, of an older version and of the own unit keep their tests. Denial entry tests: `TestJobReadNoRuleEntry` and `TestJobReadNamedSecretEntry`, which reads the `CheckSecrets` entry of one named secret. Check: `go test -run TestJobRead ./internal/outputsharesvc/ ./internal/api/inventory/ ./internal/api/tfe/`.
- [ ] 2.3 `GET` and `PUT` on one rule, the states, the warnings and the body limit. Removal tests: `TestRuleOutputsHostile` and `TestRuleStatesUnknown`, which also proves that a failed read of the states keeps the 201 of a save. Check: `go test -run TestRule ./internal/api/inventory/`, and `make clients-check`.

## 3. The user path

- [ ] 3.1 The e2e step: a rule with a list, a job of the other tool that gets only this output, a change of the list, and a plain output that turns secret, on SQLite and PostgreSQL. Check: `go test -tags e2e -run TestSharingRuleOutputs ./e2e/`.
- [ ] 3.2 `docs/guides/output-sharing.md`: the two lists, the states, and that no secret value reaches a job yet. Check: `make docs-lint`, and the usability walk from the page alone.
- [ ] 3.3 `GLOSSARY.md`: the entry "Sharing rule" says that a rule can limit the outputs. Check: `make docs-lint`.
- [ ] 3.4 `make check` reports zero findings. Confirmed by: CI.
