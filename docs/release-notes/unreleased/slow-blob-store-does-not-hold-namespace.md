### A slow blob store does not hold a namespace

- The server now writes the item key of a new update, plan or log to the blob
  store before it starts the database transaction. Earlier builds wrote it in
  the transaction, so a slow blob store held all other writes of the namespace.
- When the blob write fails, the server starts no transaction and stores no
  update, plan or log.
- When the transaction then fails, the encrypted key can stay in the blob store.
  No record names it, and it opens nothing.
- What to do: nothing.
