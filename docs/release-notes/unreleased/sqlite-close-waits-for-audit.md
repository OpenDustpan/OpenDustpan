### The SQLite store waits for each running call

- Some calls of the SQLite store, for example the write of an audit entry, did
  not hold the lock of the store. The end of the server and the database swap
  of an online restore did not wait for them.
- Such a call could then use a database file that the server had closed or
  replaced. After a restore, its audit entry could be lost.
- Each of these calls now holds the lock, so a stop and a restore wait for it.
- What to do: nothing.
