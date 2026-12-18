## Context

The store refuses a second running backup or restore with a sentinel and no ID. The handler can read the running row through the services it already holds.

## Decisions

1. **Lookup in the handler.** `refineStartError` lists the rows after `ErrAlreadyRunning` or `ErrRestoreRunning` and names the first running row. No port changes.
2. **Plain 409 when no row runs.** The sentinel answer stays.
3. **Audit in the error branch.** `auditRefusedRestore` writes the entry with the status class of the answer.

## Risks

- The list read is one more query on a refusal. A refusal is rare.
