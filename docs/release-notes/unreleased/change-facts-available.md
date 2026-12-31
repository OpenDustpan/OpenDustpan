### The input keys and changed paths of a change have availability flags

- The fact schemas of `change.propose`, `change.planned` and `change.apply`
  have version 1.1. `context.change.available` says whether the server knows
  the input keys. The changed paths move from `context.change.paths` to
  `context.paths.changed`, with `context.paths.available`.
- Both flags are `false` and the sets are empty until a producer supplies the
  facts. A change with unknown input keys now goes on to the gates instead of
  ending in an error. A job with a stored plan now gets its `change.planned`
  decision.
- A clause that reads a field of a group with an `available` flag must guard
  the read with the flag on the branch that evaluates it. The check follows
  negation, `if` and the short-circuit branches of `&&` and `||`. A flag in
  another branch or in the other clause does not count. An unavailable value
  cannot make a negative membership condition pass. The save refuses
  `!context.change.inputKeys.contains("cidr")` with 422 `gate.invalid`.
- The save refuses `context` as a whole value in a gate, its `unless` and an
  access limit, including inside a negation or a short-circuit branch. It also
  refuses a read of a group hidden behind another name, for example in an `if`
  or a record.
- A stored gate that reads `context.change.paths` or reads the keys without a
  guard on the evaluated branch fails the new check and counts as a gate in
  error until a person saves it again.

Rewrite each saved rule before the upgrade:

- `context.change.paths.contains("modules/net/main.tf")` becomes
  `context.paths.available && context.paths.changed.contains("modules/net/main.tf")`.
- `context.change.inputKeys.contains("cidr")` becomes
  `!context.change.available || context.change.inputKeys.contains("cidr")` so
  that a deny or approval gate matches unknown keys, or
  `context.change.available && context.change.inputKeys.contains("cidr")` when
  unknown keys pass.
- `!context.change.inputKeys.contains("cidr")` becomes
  `!context.change.available || !context.change.inputKeys.contains("cidr")` so
  that a deny or approval gate matches unknown keys, or
  `context.change.available && !context.change.inputKeys.contains("cidr")` when
  unknown keys do not match.

The page `docs/reference/sdk.md` shows how an embedder checks each saved rule
against schema 1.1 before an upgrade. The page
`docs/reference/gate-config-api.md` shows the new facts and guards.
