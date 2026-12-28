## Context

RFC 89 asks for a conflict when a code location or a job that is not terminal names the connection.

## Decisions

1. **Count in the transaction of the delete.** One statement counts the settings and the open jobs of the namespace. It uses the index of the open jobs.
2. **One sentinel.** `forge.ErrConnectionInUse` carries the repair. The API answers it with 409.
3. **A blocked job is terminal.** The condition on the state is the one of the index of the open jobs, which does not hold blocked jobs.

## Risks

- The statement reads the settings of each unit in the namespace. A person deletes a connection rarely.
- A settings body or an open job body that is not JSON stops each delete in its namespace. The delete fails closed. No request can store such a body: it needs a write to the database from outside.
