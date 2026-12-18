Issue: #4431.

## Why

**Persona: operator.** An operator runs a server whose store can stall. The reads of the runner and of the claim, for the audit entry of a refused exit report, ran on a context with no deadline, so a store that did not answer could hold the request goroutine for ever.

## What Changes

- The reads run in `unphasedEndRefusalFacts` on a context that the client cannot cancel and that has a 5 s deadline, the bound of the pre-proof entry.
- After the deadline the entry has the placeholder job and no namespace, so it lands in the installation scope.

## Decisions

- Point 2 of the issue (a separate audit Kind for the step-end entries) stays open. It changes the Kind list, the reference page and the tests together, and the issue calls it a follow-up.

## Usability

The operator sees the entry in the installation scope with a placeholder job when the store is slow, and the request ends.

## ADR check

No ADR or RFC speaks about this behavior. Conflict: none.

## Open questions

none
