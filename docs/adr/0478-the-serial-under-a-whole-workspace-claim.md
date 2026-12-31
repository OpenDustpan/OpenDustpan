# 478. The client supplies the serial under a whole-workspace claim

Status: accepted · 2026-12-30. Decided by the project owner.

Changes:

- Changes ADR 368 decision 2: the server assigns the serial only when it merges the state.

## Context

A job can send serial 43 after serial 40. The server cannot rewrite an
encrypted document. [RFC 155](../rfc/0155-the-serial-under-a-whole-workspace-claim.md)
compares the two options.

## Decision

1. **Exclusive writes (owner, 2026-12-30).** The job that holds the whole
   workspace can change the entire document. Store its exact bytes and
   serial, also when the client encrypted the state. The first valid state
   sets the lineage and the serial. Each later state must keep that lineage
   and have a higher serial. Gaps are allowed. The job cannot force a write.
2. **Commit (owner, 2026-12-30).** Both backends check the job attempt,
   the live claim, the namespace fence and the expected parent. Record the
   claim and a touch of every address in the same transaction. The parent
   must be the base or a version from this attempt. A first write needs a
   claim that recorded no state.
3. **Merged writes (owner, 2026-12-30).** Keep the rule of ADR 368 for
   merged writes. The server writes the current serial plus one into the
   merged document.

## Consequences

The server trusts the exclusive writer for changes inside encrypted state.
This decision does not enable runner applies. A job that changes resources
and fails to save its final state still needs a recovery hold.
