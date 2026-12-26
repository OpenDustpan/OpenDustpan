### A gate that uses `context` alone

- The server refuses a gate whose condition or `unless` clause uses `context`
  with no name of a fact directly after it, for example in an `if`, a record, a
  set or a comparison. The answer is 422 with `gate.invalid`. Such a clause could
  read an unknown count as 0 without a check of the flag `available`. The server
  also refuses `context.paths` with no field directly after it. The `if` of an
  ownership rule has the same rules.
- A stored gate of this form stays, and each evaluation of it gives an error. In
  `enforce` mode with `onError` `fail`, the server refuses the change. With
  `onError` `skip`, the gate counts as no match. At `state.write`, the server
  refuses the write when the read of the state also fails.
- What to do: write each fact with its name, for example
  `context.plan.available && context.plan.destroy > 0`, and save the gate again.
  A `final` gate needs a `reason` for that.
- A `GET` does not show the gates that now fail. Search the clauses of your gates
  for `context`, `context.paths` and `context["paths"]` with no `.` or `[`
  directly after it.
