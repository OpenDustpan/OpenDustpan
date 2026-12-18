Issue: #5226.

## Why

**Persona: namespace administrator.** A follows trigger declares an edge from a source unit to the unit that follows it. The manager finds the source before the write. A delete of the source can run between that find and the write. The save then leaves a declared edge on a deleted source.

## What Changes

- `ApplyPut` checks that the source of a follows trigger is a live unit in the inventory, inside the save transaction. A source that a delete removed gives `trigger.ErrUnitGone` and writes nothing.
- New method `SourceLive` on the `PutTx` of `triggerstore`, with one query for each SQL adapter.
- New conformance case `a follows trigger of a deleted source is refused`, and the harness hook `RemoveSource`.
- New test `CheckFollowerPutDeleteRace` runs a follower save and a stack delete at the same time on both stores.
- New unit cases for `CheckDeleteFollowers` (a normal delete with a follower count above 0) and for the live-source check.

## Decisions

- The error is `trigger.ErrUnitGone`, the error that the manager already gives for a missing unit. No new error.
- A forced delete is not changed. It records the follower count on the delete entry, as before.

## Usability

A person who saves a follower of a stack that a second person deleted gets "unit not found", the same answer as when the stack is deleted before the save starts.

## ADR check

No ADR or RFC speaks about this behavior. Conflict: none.

## Open questions

none
