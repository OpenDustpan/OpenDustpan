### Writes at the same time in one namespace on PostgreSQL

- Before, two of these writes at the same time in one namespace could fail with
  a server error: the release of a workspace lock that ends a job with a claim,
  a change order, a change of stack tags, and the end of an expired grant. A
  failed write changed nothing. SQLite did not have the error.
- Each of these writes now waits for the one before it. The end of a stack
  update that changes resources and a state write without a workspace lock wait
  too. A write that takes a workspace lock, and a state upload under the lock,
  do not.
- What to do: nothing. If a tool reported a server error for such a write, run
  the command again.
