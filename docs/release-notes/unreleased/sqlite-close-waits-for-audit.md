### The SQLite store waits for each running call

- Some calls of the SQLite store, for example the write of an audit entry, did
  not hold the lock of the store. The end of the server and the database swap
  of an online restore did not wait for them.
- Such a call could then use a database file that the server had closed or
  replaced. The audit entry of a call that ran during the swap of a restore
  was lost.
- Each of these calls now holds the lock, so a stop and a restore wait for it.
- A stop and a restore also wait, for at most 15 seconds, until each database
  connection closed. When one stays open, the stop reports an error, and the
  restore does not replace the database file until that connection closed.
- When a restore ended in the middle of the swap, for example because the
  server lost its claim, SQLite kept a closed database until a restart. The
  store now opens the database again after such an end.
- When the copy of the staged file of a restore fails, the log names the cause,
  for example a full disk.
- A stop now ends each running export of a backup and each running stage, swap
  and cleanup of a restore, and waits for them, so that none leaves or writes a
  file later. When one still runs after 15 seconds, the stop goes on and
  reports an error.
- What to do: nothing.
