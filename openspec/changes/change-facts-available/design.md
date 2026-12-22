## Context

The fact schema has one mechanism for a fact that the server cannot give: the flag `available` of a group. Three places read `Group.HasAvailable`: the check at save, the evaluation and the JSON form of the record. The group `change` did not use it.

## Goals and non-goals

Goal: a change with unknown input keys is evaluated, and no gate can read the keys and miss that they are unknown.

Non-goal: a producer of the keys or of the paths.

## Decisions

1. **The group `change` gets the flag.** `HasAvailable` returns true for it. The save, the evaluation and the record then follow with no special case.
2. **The flag of `change.paths` is `paths.available`.** `Group.FlagGroup` names the flag of a field, and the save and the messages use it. With the flag of the keys, a gate could read unknown paths behind known keys.
3. **A failed producer gives a warning.** The evaluation keeps no partial value, as for each other group with a flag.
4. **The minor version is 1.** The engine refuses 1.0 for the three points of a change. No tag shipped 1.0, so there is no conversion.

## Security

| Layer | Guard | Test |
| --- | --- | --- |
| Save | A clause that reads the keys or the paths names the flag of the field | Conformance case `check-refuses-unread-available` |
| Evaluation | A producer that fails or says "not known" leaves no value | `TestChangePlannedWithoutTheInputKeys` |
| Evaluation | A failed producer of a group with no flag stops the evaluation | `TestChangePlannedNeedsTheExternalChecks` |
| Engine | The engine refuses another minor version | `TestSchemaMinorPerSubject` |

## Risks

- A gate author can write a condition that names the flag and still allows a change with unknown keys. The flag in the condition makes the choice visible in the review of the gate and in the record.
