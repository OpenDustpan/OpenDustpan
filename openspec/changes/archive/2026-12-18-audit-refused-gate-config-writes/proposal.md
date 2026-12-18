Issue: #5169, #3886.

## Why

**Persona: administrator.** An administrator changes the gates, access limits, approval rules and approval defaults of a scope through the API. A refused write left no audit entry, so the administrator could not see who tried what, or why the server refused it.

## What Changes

- Each refused write or delete of a gate, an access limit, an approval rule or an approval default writes one audit entry: the caller, the object, the error code as the reason, the action of the scope level, and the time.
- The outcome is `denied`, or `failure` for a 5xx answer.
- The seed action of the entry takes the manage action of the level of the scope.
- No API shape, error text or schema changes.

## Decisions

- One wrapper on the write and delete routes writes the entry, so a new refusal path in a handler cannot answer without a record.
- A handler that already audits its own refusal marks it, so no second entry is written.

## Usability

The administrator reads the refusal in the audit log with the error code that the API answered.

## ADR check

No ADR or RFC speaks about this behavior. Conflict: none.

## Open questions

none
