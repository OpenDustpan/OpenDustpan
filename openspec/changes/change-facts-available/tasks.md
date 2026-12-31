## 1. Tests first

- [x] 1.1 SECURITY. Add the conditions with no flag to the conformance case `check-refuses-unread-available` in pkg/gate/gatetest/run_engine.go. Check: `go test ./pkg/gate/cedargo/ -run TestConformance -count=1`
- [x] 1.2 Add the evaluation tests to pkg/gate/changeplanned_test.go. Check: `go test ./pkg/gate/ -run TestChangePlanned -count=1`
- [x] 1.3 Add the version rows to pkg/gate/cedargo/schema_minor_test.go. Check: `go test ./pkg/gate/cedargo/ -run TestSchemaMinorPerSubject -count=1`

- [x] 1.4 SECURITY. Add the conditions that use the whole context to the same conformance case, and the test of the schema version of each point of a change. Check: `go test ./pkg/gate/... -run "TestConformance|TestChangePointsSchema" -count=1`
- [x] 1.5 SECURITY. Add conditions that put the flag in another branch or another clause, short-circuit and negation cases, negative membership cases, group aliases, whole context at state.write and in an access limit's negation and short-circuit branches. Check: `go test ./pkg/gate/cedargo/ -run 'TestConformance|TestCheck|TestEvaluate' -count=1`
- [x] 1.6 SECURITY. Add the test of a stored legacy gate with old `change.paths` or an unguarded read, validated before use. Check: `go test ./pkg/gate/ -run 'TestStoredLegacyChangeRulesFailBeforeUse|TestStoredGateWithTheWholeContextFails' -count=1`
- [x] 1.7 Add the test that a negative membership condition with no guard does not pass on unknown keys, and that both flags stay false without a producer. Check: `go test ./pkg/gate/ -run 'TestChangePlannedNegativeMembershipNeedsTheGuard|TestChangePlannedWithoutTheInputKeys' -count=1`

## 2. Implementation

- [x] 2.1 Add the flag and move the changed paths in pkg/gate/facts.go, pkg/gate/changeplanned.go and pkg/gate/cedargo/schema.go. Check: `go test ./pkg/gate/... -count=1`
- [x] 2.2 Set the version 1.1 in the starter pack of internal/gatepack. Check: `go test ./internal/gatepack -count=1`
- [x] 2.3 SECURITY. Require the flag on the evaluated branch in `checkClauseReads`, with short-circuit, `if` and negation paths, in pkg/gate/cedargo/policy.go. Check: `go test ./pkg/gate/cedargo/ -count=1`
- [x] 2.4 SECURITY. Refuse the whole context and hidden groups in each gate clause, each fact group and each access limit in pkg/gate/cedargo/policy.go. Check: `go test ./pkg/gate/cedargo/ -count=1`

## 3. Side effects

- [x] 3.1 Regenerate `internal/tools/sdksurface/api.txt` with its generator. The API description does not change, because no published route has the facts yet. Check: `make sdk-surface` and `go test ./pkg/dustpan -run TestAPIDescriptionGolden -count=1`
- [x] 3.2 Write ADR 456 and its change links to ADR 226 decisions 2, 3, 4 and 13. Check: `make docs-lint`
- [x] 3.3 Accept ADR 456 on 2026-12-31 with the confirmed decision, the no-tag confirmation, the migration example and the stored-rule validation. Regenerate the ADR index and decision file. Check: `make adr-index adr-decisions` and `git diff --exit-code docs/adr/INDEX.md .repowise/decisions.yaml`
- [x] 3.4 Update the user docs and release notes for the guard rule, the renamed field, the new facts and the migration example. Check: `make docs-lint`
- [x] 3.5 Update the OpenSpec proposal, design, spec and tasks to the confirmed decision and remove owner-decision wording. Keep the separate issue #6541 for the first real producer that fills the flags. Check: `make openspec-validate`

## 4. Definition of done

- [ ] 4.1 `make check` reports zero findings. Confirmed by: the agent runs the focused gate, gatepack, decision record, docs and OpenSpec checks; CI runs the rest.
