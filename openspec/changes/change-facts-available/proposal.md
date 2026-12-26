---
version: 8
---

Issue: #1033.

## Why

**Persona: namespace administrator.** A namespace administrator writes a gate at `change.planned` that reads the input keys of a change. A runner job that applies a commit has no input keys that the server knows. No job calls the evaluation yet. The evaluation on main refuses a change with no input keys, also when no gate reads them, so each such job would fail. An empty set would be worse: the condition `!context.change.inputKeys.contains("cidr")` would be true for a change that edits `cidr`.

The user path this change must make work:

1. **API.** Save a gate with `context.change.available` in its condition. The save answers 200.
2. **API.** Save a gate that reads `context.change.inputKeys` and not the flag. The save answers 422 and names the flag.
3. **API.** After a job calls `change.planned`, read the decision record of the change. The facts say whether the server knew the keys.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| 422 `gate.invalid` when a condition reads the keys or the changed paths and does not read the flag of the group | Each clause that reads `context.change` must read `context.change.available`. | `PUT /api/dustpan/v1/namespaces/{namespace}/gates/{id}` |
| 422 `gate.invalid` when a gate or an access limit uses `context` as a whole value | Name one fact or group after `context`, for example `context.principal`. | `PUT /api/dustpan/v1/namespaces/{namespace}/gates/{id}` or `PUT /api/dustpan/v1/namespaces/{namespace}/access-limits/{id}` |

Evidence for the claims above:

- The evaluation fails with no producer of the facts `change`. Proof: `produceGroup` in `pkg/gate/changeplanned.go`.
- The save refuses a read with no flag. Proof: `checkClauseReads` in `pkg/gate/cedargo/policy.go`.

## What Changes

- The fact group `change` gets the field `available`.
- The field `change.paths` moves to `paths.changed`, because `paths.available` already says whether the server knows the changed paths.
- The evaluation of a change goes on when the server does not know the input keys.
- The save refuses each gate and each access limit that uses `context` as a whole value.
- The fact schemas of `change.propose`, `change.planned` and `change.apply` have the version 1.1.

Out of scope:

- A producer of the input keys. No job that reaches `change.planned` has edits or blueprint inputs yet, so `change.available` is always `false` on this version.
- A producer of the changed paths.
- The call of `change.planned` from the job path. No job calls the evaluation yet.

Open questions: none.

## Usability

Where the path still costs the person time or surprises them:

- A gate that reads the input keys always takes the path for unknown keys until a job supplies them.
- A gate that reads the keys and does not match on `!context.change.available` allows a change with unknown keys. The condition says so, and the record shows the flag.

## What main already does

Each fact names its file and function on main. The change specifies only the difference.

- `Group.HasAvailable` names the groups with a flag. The save, the evaluation and the record read it. (`pkg/gate/facts.go`)
- `produceGroup` refuses the evaluation for a missing producer of a group with no flag. (`pkg/gate/changeplanned.go`)
- No code on main fills the group `change` or the group `paths` outside a test.
- No built-in gate and no starter pack reads the group `change`. (`internal/gatepack`)

## ADR check

Each quote is copied from the file in `docs/adr/`.

**ADR 226: Facts: typed, versioned fact documents** (owner-tagged: decisions 3, 13).

- Decisions that apply: 2, 3, 4, 13, 14.
- Quote: "A fact that a producer can fail to give belongs to a group with an `available` flag."
- Effect: the group `change` gets the flag, and the changed paths go to the group that has their flag.
- Conflict: yes, with the text of decision 13, which is owner-tagged. It says "The server matches the globs in Go against `change.paths`." This change renames the field to `paths.changed`. The match does not change. The owner decides on the new name with ADR 456, and the change does not merge before that. Decision 4 is not owner-tagged and does not agree with decision 3. Decision 2 says "A removed or changed field is a new major version." The move of the field is a minor version here, because no tag shipped 1.0. ADR 456 changes decisions 2, 4 and 14 also.

**ADR 456: The input keys of a change have an available flag** (proposed until the project owner confirms).

- Decisions that apply: 1 to 5.
- Quote: "When the server does not know the input keys, `change.available` is `false`, the three sets are empty, and the evaluation goes on."
- Effect: this change implements the ADR.
- Conflict: none.
