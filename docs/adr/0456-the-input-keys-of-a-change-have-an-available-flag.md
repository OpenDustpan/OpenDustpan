# 456. The input keys of a change have an available flag

Status: accepted · 2026-12-31. Decided by the project owner.

Changes:

- Changes ADR 226 decision 2: the move of `change.paths` to `paths.changed` gives the minor version 1.1. This is a one-time exception before the first release, because no tag shipped version 1.0.
- Changes ADR 226 decision 3: the flag rule requires the flag on the branch that evaluates a read. The save also refuses the whole context in each gate and each access limit.
- Changes ADR 226 decision 4: the group `change` has the flag `available`, and the changed paths are in the group `paths`.
- Changes ADR 226 decision 13: the name `paths.changed` replaces `change.paths`.

## Context

ADR 226 decision 3 is an owner decision. A fact that a producer can fail to
give belongs to a group with an `available` flag, and the save refuses a
condition that reads such a fact and does not read the flag.

ADR 226 decision 4 put `inputKeys`, `secretKeys`, `truncatedKeys` and `paths`
in the group `change`, which has no flag. The two decisions do not agree,
because the server cannot always give these facts:

- The input keys are the key paths of the edits of a job start (ADR 213
  decision 4). A runner job that applies a commit has no edits, so the server
  does not know its input keys.
- The server does not know the changed paths of a change with no commit (ADR
  226 decision 13).

With no flag, the server had two choices, and both are wrong. An empty set says
that no input changes. The condition
`!context.change.inputKeys.contains("cidr")` is then true for a change that
edits `cidr`. A refusal of the evaluation stops each runner job, also when no
gate reads the keys.

On 2026-12-31 the repository has no Git tag (`git tag -l` is empty).
The unreleased release notes say "OpenDustpan has no tagged release yet."
ADR 73 decision 1 allows a breaking change before 1.0, but the tool-compatible
APIs do not change. So no 1.0 contract for these fact schemas shipped. The
owner approved the one-time pre-release exception: the fact schemas of the
three points of a change get version 1.1 and have no conversion from 1.0.

## Decision

1. **The group `change` has the flag `available`.** The group holds
   `available`, `inputKeys`, `secretKeys` and `truncatedKeys`. When the server
   does not know the input keys, `change.available` is `false`, the three sets
   are empty, and the evaluation goes on. A runner job that applies a commit
   has `change.available == false`. `change.available` stays `false` and the
   sets stay empty until a producer fills them. A producer that fails leaves
   no partial value and writes a warning that hides the cause.
2. **The changed paths are in the group `paths`.** The new field
   `paths.changed` replaces `change.paths`. `paths.available` tells whether the
   server knows them, as for `paths.touches` and `paths.only`. One flag then
   answers one question. ADR 226 decision 13 is an owner decision and has the
   name `change.paths` in its text. Only the name changes. The match of the
   globs, `paths.touches` and `paths.only` stay as they are.
   `paths.available` stays `false` and `paths.changed` stays empty until a
   producer fills them. Unknown values fail closed: a group with `available`
   false keeps its zero values, and a read of it is valid only behind the flag.
3. **The save requires the flag on the branch that evaluates a read.** A
   clause that reads a field of a group with an `available` flag names the flag
   of that group on the branch that evaluates the read. The check follows
   negation, the short-circuit branches of `&&` and `||`, and `if`. A flag in
   the other branch or in the other clause does not count. An unavailable value
   cannot make a negative membership condition pass: the save refuses
   `!context.change.inputKeys.contains("cidr")`.
   `context.change.available && !context.change.inputKeys.contains("cidr")`
   matches only known keys, and
   `!context.change.available || !context.change.inputKeys.contains("cidr")`
   matches unknown keys explicitly, as a fail-closed deny or approval gate.
   A condition, an `unless` or an access limit cannot use `context` as a whole
   value, including inside a negation or a short-circuit branch. A group cannot
   hide behind another name either, for example in an `if` or a record before
   its field is read. The rule for `context` holds for each fact group, for
   each gate at each decision point including `state.write`, and for each
   access limit. The save does not prove that the flag has an effect on the
   result.
4. **A built-in gate or a starter pack that reads the keys fails closed.** It
   treats `change.available == false` as a match of its deny or approval
   outcome, as ADR 226 decision 3 says. No built-in gate and no starter pack
   reads the keys in this version.
5. **The schema version is 1.1.** The fact schemas of `change.propose`,
   `change.planned` and `change.apply` have the version 1.1. No tag shipped the
   version 1.0, so the server has no conversion and refuses schema 1.0 for
   these points. Before the server uses a stored gate, it checks the gate again
   against schema 1.1 with the rules of the save. A gate that does not pass
   counts as a gate in error. An embedder checks each stored rule with
   `gate.Engine.Check` and schema 1.1 before it upgrades a server that holds
   saved rules.

## Migration for embedders

Rewrite each stored rule before the upgrade:

- `context.change.paths.contains("modules/net/main.tf")` becomes
  `context.paths.available && context.paths.changed.contains("modules/net/main.tf")`.
- `context.change.inputKeys.contains("cidr")` becomes
  `!context.change.available || context.change.inputKeys.contains("cidr")` so
  that a deny or approval gate matches unknown keys, or
  `context.change.available && context.change.inputKeys.contains("cidr")`
  when unknown keys pass.
- `!context.change.inputKeys.contains("cidr")` becomes
  `!context.change.available || !context.change.inputKeys.contains("cidr")` so
  that a deny or approval gate matches unknown keys, or
  `context.change.available && !context.change.inputKeys.contains("cidr")`
  when unknown keys do not match.

Check each stored rule against the new schema before the upgrade. The code
below checks a gate at a change point. Add the path sets that the rule reads
to `Schema.PathSets`:

```go
schema := gate.Schema{Version: gate.SchemaVersion{
	Subject: string(g.DecisionPoint), Major: 1, Minor: 1,
}}
diags, err := engine.Check(ctx, schema, []gate.Policy{{
	ID: g.PolicyID(), Version: g.Version, Kind: gate.PolicyGate,
	Point: g.DecisionPoint, Condition: g.Condition, Unless: g.Unless,
}})
```

A diagnostic means that the rule fails the new check. Save the rewritten rule
again before the upgrade.

## Consequences

- A runner job passes `change.planned` when no gate stops it.
- A gate that reads the input keys says itself what happens when the server
  does not know them.
- Until a job has edits or blueprint inputs, a gate that reads the input keys
  always takes the path for unknown keys. The first real `change.planned`
  producer that fills them is tracked separately.
- Any saved gate that reads `change.paths` or reads the keys without a guard
  on the evaluated branch fails the check and counts as a gate in error until a
  person saves it again.
