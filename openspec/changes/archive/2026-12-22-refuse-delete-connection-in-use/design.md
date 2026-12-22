## Context

RFC 89 asks for a conflict when a code location or a job that is not terminal names the connection.

## Decisions

1. **Count in the transaction of the delete.** One statement counts the settings and the open jobs of the namespace. It uses the index of the open jobs.
2. **One sentinel.** `forge.ErrConnectionInUse` carries the repair. The API answers it with 409.
3. **A blocked job is terminal.** The index of the open jobs holds blocked jobs, so the statement excludes them.

## Risks

- The statement reads the settings of each unit in the namespace. A person deletes a connection rarely.
