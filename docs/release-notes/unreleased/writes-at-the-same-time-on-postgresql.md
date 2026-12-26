### Writes at the same time in one namespace on PostgreSQL

- Before, two writes at the same time in one namespace could fail with a server
  error when each one wrote an audit entry. Examples are the release of a
  workspace lock or a state write without a lock, when it ends a job with a
  claim, a change order, and a change of stack tags. A failed write changed
  nothing. SQLite did not have the error.
- The sweep of expired grants could fail for the same reason. It wrote a warning
  to the log and tried again later.
- Now each of these writes waits for the one before it. The end of a stack
  update that changes resources waits too. Other writes of the namespace can
  wait for one of these writes, but do not wait for each other.
- What to do: nothing for a new failure. If the release of a workspace lock
  failed with this error before, the workspace can still have its lock. Release
  the lock, for example with `tofu force-unlock`.
