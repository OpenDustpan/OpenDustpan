---
version: 1
---

Issue: #3920.

## Why

**Persona: runner operator.** Two runner jobs apply disjoint changes to one workspace. The operator expects a claim on a stale base to be refused, and a claim on the current state version to be accepted, also after an operator restores a backup.

Evidence on main:

- The merge path records the touched addresses after each claim-bound commit (`pkg/workspace/claim_merge.go`, call of `NoteCommitted`). This part of the issue is on main.
- The touched-base check reads every touch of the workspace and refuses any claim that shares an address with one (`checkClaimDisjoint` in `pkg/workspace/claim_register.go`). It does not compare the touch with the base. So after one merge changes `aws_instance.a`, each later claim on that address is refused with 422 `claim-stale-base`, also a claim on the current version. The spec requires a refusal only for a touch "after its base".
- A restore empties `workspace_claim_touches` (`backup.EmptiedTables`) and brings back the state versions. After a restore, a claim on a base before the restore passes the check (fail open).
- No e2e step shows the 422 `claim-stale-base` answer.

## What Changes

- A touch carries the serial of its version (`ClaimTouch.Serial`) and a flag for a touch of every address (`ClaimTouch.All`). `ClaimStore.AddClaimTouch` takes a `ClaimTouch`. `NoteCommitted` takes the committed state version, so the touch gets its serial. NEW columns `serial` and `all_addresses` of `workspace_claim_touches` in the baseline of each dialect, and in the backup column lists.
- The touched-base check counts a touch only after the base: a touch of another version whose serial is not below the serial of the base. A touch of the same serial as the base counts, so two versions of one serial fail closed.
- A touch of every address refuses each address.
- `ValidateClaimTouch` refuses a touch with no version, a negative serial, no address, or a touch of every address that names an address. The memory store and both SQL stores check it on write, and the SQL stores check it on read, so a damaged row fails the registration.
- The registry checks that the version store returned the base of the workspace before it uses the serial.
- A restore records, in the swap transaction, one touch of every address for the current state version of each workspace. A claim on a base before the restore is then refused as stale, and a claim on the current version is accepted.
- An e2e step after two merges: a claim of the local wrapper on the first base and a touched address answers 422 `claim-stale-base`, and a claim on the current version and the same address is accepted.
- `docs/guides/claims.md` says which versions count and what a restore does.

Out of scope: moving the touch into the commit transaction of the merge (it runs in its own fenced transaction right after the commit, as on main), touches for plain uploads that hold no claim, and the end of a claim at the lapse of a lease, which waits for an owner decision.

Upgrade path: none. No tag shipped the table, so the baseline of each dialect changes in place.

## ADR check

**ADR 322:** one baseline for each dialect until the first tag, edited in place.
- Effect: the two columns go into the baselines. Conflict: none.

**ADR 250:** each layer stops the attack alone, with a test for each.
- Effect: the registry, each store on write and on read, the table CHECK and the restore each have a hostile test and a mutation check. Conflict: none.

**ADR 12 and ADR 13:** shared code stays tool-neutral; claims are a workspace concept.
- Effect: the change stays in the `workspace` package and its stores. Conflict: none.

## Open questions

none

Questions considered and answered:

- Rebuild the touches after a restore, or refuse a claim on a base older than the restore? The issue allows either. A rebuild needs the addresses that each restored version changed, which the server does not store. So the restore records a touch of every address for the current version of each workspace.
- Which touches count for a base? The spec says a touch "after its base". The serial orders the versions of a workspace. A tie of serials counts, so the check fails closed.
