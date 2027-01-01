### Writes that need a namespace alone get their turn on PostgreSQL

- Before, constant state writes in one namespace could hold up a write that needs the
  namespace alone. Examples are the renewal of a workspace claim, a change of a job and
  a change of a setting. After 25 seconds the write failed with a statement timeout. A
  claim whose renewals fail for 90 seconds ends. SQLite did not have the error.
- It needed many state writes at the same time and more than a few database
  connections in total, for example two instances with the default pool.
- Now the writes of one namespace wait in a queue. State writes still run at the same
  time, and a write that needs the namespace alone runs after the ones before it.
- A write keeps its namespace for at most 20 seconds. Then PostgreSQL ends the
  transaction, nothing of the write is stored, and the server answers 503 with
  `Retry-After`. The log names the operation. The setting
  `database.postgres.fencedWriteTimeout` shows the limit, and nothing makes it longer.
- What to do: nothing.
