### A gate that uses `context` alone

- The server refuses a gate whose condition or `unless` clause uses `context`
  with no name of a fact directly after it, for example in an `if`, a record, a
  set or a comparison. The answer is 422 with `gate.invalid`. Such a clause could
  read an unknown count as 0 without a check of the flag `available`.
- A stored gate of this form stays, and each evaluation of it gives an error. In
  `enforce` mode with `onError` `fail`, the server refuses the change. With
  `onError` `skip`, the gate counts as no match.
- What to do: write each fact with its name, for example
  `context.plan.available && context.plan.destroy > 0`, and save the gate again.
