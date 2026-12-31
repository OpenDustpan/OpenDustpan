---
version: 8
---

Issue: #1033.

## Why

**Persona: namespace administrator.** A namespace administrator writes a gate at `change.planned` that reads the input keys of a change. A runner job that applies a commit has no input keys that the server knows. The plan decider on main calls `change.planned`, and the evaluation refuses each job because the group `change` has no flag and no producer. An empty set would be worse: the condition `!context.change.inputKeys.contains("cidr")` would be true for a change that edits `cidr`.

The user path this change must make work:

1. **API.** Save a gate with `context.change.available` on the branch that reads the keys. The save answers 200.
2. **API.** Save a gate that reads `context.change.inputKeys` with no guard on that branch. The save answers 422 and names the flag.
3. **API.** After a job calls `change.planned`, read the decision record of the change. The facts say whether the server knew the keys.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| 422 `gate.invalid` when a clause reads the keys or the changed paths without the flag on the branch that evaluates the read | Each clause that reads `context.change` must guard the read with `context.change.available` on the branch that evaluates it. | `PUT /api/dustpan/v1/namespaces/{namespace}/gates/{id}` |
| 422 `gate.invalid` when a gate or an access limit uses `context` as a whole value, also in a negation or a short-circuit branch | Name one fact or group after `context`, for example `context.principal`. | `PUT /api/dustpan/v1/namespaces/{namespace}/gates/{id}` or `PUT /api/dustpan/v1/namespaces/{namespace}/access-limits/{id}` |

Evidence for the claims above:

- The evaluation fails with no flag for the group `change`. Proof: `produceGroup` in `pkg/gate/changeplanned.go`.
- The save refuses a read with no guard on the evaluated branch. Proof: `checkClauseReads` in `pkg/gate/cedargo/policy.go`.

## What Changes

- The fact group `change` gets the field `available`. The group `paths` gets `changed`, and `change.paths` moves to `paths.changed`.
- The evaluation of a change goes on when the server does not know the input keys. `change.available` and `paths.available` stay false and the sets stay empty until a producer fills them.
- The save requires the flag of the group on the branch that evaluates each read, including negations, short-circuit branches and `if`. An unavailable value cannot make a negative membership condition pass.
- The save refuses each gate, each `unless` and each access limit that uses `context` as a whole value or hides a group behind another name, for each fact group and also at `state.write`.
- The fact schemas of `change.propose`, `change.planned` and `change.apply` have the version 1.1. The owner approved this one-time pre-release exception on 2026-12-31 after confirming that no tag shipped and no 1.0 contract shipped (`git tag -l` is empty and `docs/release-notes/unreleased.md` says that OpenDustpan has no tagged release yet).
- The server validates each stored gate against schema 1.1 with the rules of the save before it uses it. The user docs give embedders a migration example and the check to run before an upgrade.

Out of scope:

- A producer of the input keys or of the changed paths. Both flags stay false on this version.
- The first real `change.planned` producer that fills the input keys and changed paths, so that the flags become true. It is tracked separately in #6541. The plan decider on main already calls the evaluation.

Open questions: none.

## Usability

Where the path still costs the person time or surprises them:

- A gate that reads the input keys always takes the path for unknown keys until a producer supplies them.
- A gate that reads the keys and does not match on `!context.change.available` allows a change with unknown keys. The condition says so, and the record shows the flag.
- A saved gate that reads `change.paths` or reads the keys without a guard on the evaluated branch fails the check and counts as a gate in error until a person saves it again. The migration example in `docs/reference/sdk.md` shows the rewrite.

## What main already does

Each fact names its file and function on main. The change specifies only the difference.

- `Group.HasAvailable` names the groups with a flag. The save, the evaluation and the record read it. (`pkg/gate/facts.go`)
- `produceGroup` refuses the evaluation for a missing producer of a group with no flag. (`pkg/gate/changeplanned.go`)
- The plan decider evaluates the gates at `change.planned` for a job with a stored plan. (`pkg/dustpan/plangates.go`)
- No code on main fills the group `change` or the group `paths` outside a test.
- No built-in gate and no starter pack reads the group `change`. (`internal/gatepack`)

## ADR check

Each quote is copied from the file in `docs/adr/`.

**ADR 226: Facts: typed, versioned fact documents** (owner-tagged: decisions 3, 13).

- Decisions that apply: 2, 3, 4, 13, 14.
- Quote: "A fact that a producer can fail to give belongs to a group with an `available` flag."
- Effect: the group `change` gets the flag, and the changed paths go to the group that has their flag.
- Conflict: none after ADR 456. Decision 13 is owner-tagged and says "The server matches the globs in Go against `change.paths`." ADR 456 changed decision 13 to the name `paths.changed`, with no change to the match. ADR 456 also changed decisions 2, 3 and 4 with the owner decision of 2026-12-31. Decision 4 did not agree with decision 3. Decision 2 says "A removed or changed field is a new major version." The move of the field is the minor version 1.1 here under the one-time pre-release exception, because no tag shipped 1.0.

**ADR 456: The input keys of a change have an available flag** (accepted · 2026-12-31, decided by the project owner).

- Decisions that apply: 1 to 5.
- Quote: "The save requires the flag on the branch that evaluates a read." and "The fact schemas of `change.propose`, `change.planned` and `change.apply` have the version 1.1."
- Effect: this change implements the ADR.
- Conflict: none.
