## Context

The fact schema has one mechanism for a fact that the server cannot give: the flag `available` of a group. Three places read `Group.HasAvailable`: the check at save, the evaluation and the JSON form of the record. The group `change` did not use it.

## Goals and non-goals

Goal: a change with unknown input keys is evaluated, and the save refuses a gate that reads the keys or the changed paths without the flag on the branch that evaluates the read.

Non-goal: a producer of the keys or of the paths. Both flags stay false until a producer fills them. The first real `change.planned` producer that fills them is tracked separately in #6541. The plan decider on main already calls the evaluation.

## Decisions

1. **The group `change` gets the flag.** `HasAvailable` returns true for it. The save, the evaluation and the record then follow with no special case. A missing or failed producer leaves `change.available` false and the sets empty, with no partial value.
2. **The changed paths move to `paths.changed`.** With `change.paths` in place, one flag would answer two questions, and a gate could read the paths behind the flag of the keys. The other choice was a new group for the keys. It would rename three fields. A third choice keeps `change.paths` and lets the save ask for `paths.available` when a clause reads it. That keeps the name of ADR 226 decision 13, but it adds a rule that no other fact has. The owner approved the move and the one-time pre-release schema 1.1 exception on 2026-12-31, after confirming that no tag shipped and no 1.0 contract shipped.
3. **A failed producer gives a warning.** The evaluation keeps no partial value, as for each other group with a flag. A gate that reads the unpopulated group sees `available` false and empty sets.
4. **The minor version is 1.** The engine refuses 1.0 for the three points of a change. No tag shipped 1.0, so there is no conversion. A stored gate is checked again against 1.1 before use, and a gate that fails counts as a gate in error. The docs give embedders a migration example and the pre-upgrade check.
5. **The flag guards the evaluated branch.** `checkClauseReads` walks each clause with the branch guards of `&&`, `||`, `if` and `not`. A read of a field of a group with a flag requires the flag on every path that evaluates it. A flag in the other branch or the other clause does not count. An unavailable value cannot make a negative membership condition pass: `!context.change.inputKeys.contains("cidr")` is refused, `context.change.available && !context.change.inputKeys.contains("cidr")` matches only known keys, and `!context.change.available || !context.change.inputKeys.contains("cidr")` matches unknown keys explicitly as fail closed.
6. **The whole context is refused everywhere.** `checkWholeContext` refuses `context` as a whole value, including inside a negation or a short-circuit branch, for every fact group, for a gate at each point including `state.write`, for both clauses of a gate, and for each access limit. A group hidden behind a record or an `if` still counts as a read of the whole group and needs its flag.

## Contract

- `gate.ChangeFacts` has the new field `Available bool` (`"available"`).
- `func (g Group) HasAvailable() bool` returns true for `GroupChange` also.
- `gate.PathFacts` has the new field `Changed []string` (`"changed"`), and `gate.ChangeFacts` loses `Paths`.
- `ConfigService.PutGate` returns `gate.ErrInvalid` for a condition or an `unless` that reads a field without the flag on the evaluated branch, or uses `context` as a whole value.
- The save of an access limit returns `gate.ErrInvalid` for a limit that uses `context` as a whole value, also in a negation or a short-circuit branch.
- The fact schemas of `change.propose`, `change.planned` and `change.apply` are 1.1 in `pkg/gate/cedargo/schema.go` and the starter pack in `internal/gatepack`.
- No route and no stored table changes.

## Security

| Layer | Guard | Test |
| --- | --- | --- |
| Save | A clause that reads the keys or the paths names the flag on the branch that evaluates the read, including short-circuit and negation | Conformance cases `check-refuses-unread-available` and `check-accepts-valid` |
| Save | An unavailable value cannot make a negative membership test pass | Cases in `check-refuses-unread-available`, `TestChangePlannedNegativeMembershipNeedsTheGuard` |
| Save | A group hidden behind a record or an `if` needs its flag | `TestCheckRefusesAnotherNameForAGroup` |
| Save | A gate or an access limit cannot use `context` as a whole value, in a condition, `unless`, negation or short-circuit branch, for each fact group and at `state.write` | Conformance cases `check-refuses-whole-context`, `check-refuses-indirect-context`, and `TestCheckRefusesTheWholeContext` |
| Evaluation | A stored gate with an unguarded read or old `change.paths` fails the check before it decides, and counts as a gate error | `TestStoredLegacyChangeRulesFailBeforeUse`, `TestStoredGateWithTheWholeContextFails`, `TestReconcileAsksTheGateService` |
| Evaluation | A producer that fails or says "not known" leaves no value | `TestChangePlannedWithoutTheInputKeys` |
| Evaluation | A failed producer of a group with no flag stops the evaluation | `TestChangePlannedNeedsTheExternalChecks` |
| Engine | The engine refuses another minor version | `TestSchemaMinorPerSubject` |

## Risks

- A gate author chooses the guard that gives the outcome they want for unknown facts: `context.change.available && ...` lets unknown keys pass, and `!context.change.available || ...` matches unknown keys. The flag in the condition makes the choice visible in the review of the gate and in the record.
- A document above its limit has an empty set and `change.available` true. A gate that denies on a key must also match `context.document.truncated.contains("change.inputKeys")`, as ADR 226 decision 14 says for the built-in gates.
- No producer fills `change` or `paths` in this version, so both flags are always false. A gate that requires known keys never matches until the separate producer work in #6541 lands.
