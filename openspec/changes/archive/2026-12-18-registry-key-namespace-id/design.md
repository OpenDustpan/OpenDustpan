## Context

The storage by ID is on main. Only the test cases of the issue are missing.

## Decisions

1. **Harness functions.** `KeyHarness` gets `Rename` and `Purge`. The SQL adapters implement them with a statement on the test database, because the store has no operation to rename or purge a namespace. The in-memory fake of the suite leaves them nil, and the two cases are skipped.
2. **Purge removes the keys first.** The foreign key refuses the removal of a namespace that has keys, so `Purge` deletes the keys of the namespace and then the namespace, as the purge of a namespace does.
