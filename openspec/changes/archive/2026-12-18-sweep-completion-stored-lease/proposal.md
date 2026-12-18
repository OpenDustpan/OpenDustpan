Issue: #4578.

## Why

**Persona: operator.** An operator runs sweeps. A sweep completion compared the lease that the caller presented, not the lease that the store holds, so a caller with a fresh copy of a lease that had ended could reach the later checks.

## What Changes

- `completionClaim` (SQLite and PostgreSQL) refuses a completion when the stored lease of the durable operation has ended, and still refuses a copy with no expiry or with an expiry in the past.
- New conformance case with a stored lease that ended and a fresh copy, and a harness hook `ClaimScanFor`.
- A log test for `logMissingSweepStores`.

## Decisions

- The new check is a defense-in-depth layer: `endClaim` checks the stored lease again, so the conformance case cannot fail by mutation of this check alone. It guards the port contract.

## Usability

The operator sees no difference: a completion under a lease that ended is lost, as before.

## ADR check

No ADR or RFC speaks about this behavior. Conflict: none.

## Open questions

none
