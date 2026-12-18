---
version: 1
---

Issue: #3554.

## Why

**Persona: namespace administrator.** A namespace administrator deletes a sweep target and creates a new target with the same name. The new target must start with no sweep of the old one.

Today a sweep stores the name of its target in `unmanaged_scans.target`, and `unmanaged_targets` has no stable ID. The new target `aws` therefore takes over the sweeps of the deleted target `aws`:

1. A sweep of target `aws` is in the match status. The delete of the target leaves the sweep as it is.
2. A person creates a new target `aws`.
3. `StartScan` returns `ErrScanBusy`, because the count of open sweeps matches the old sweep by name. `Scans` lists the old sweeps as history of the new target.

Evidence: the issue gives the queries `CancelUnmanagedScansOfTarget`, `CountOpenUnmanagedScansOfTarget` and `ListUnmanagedScans` that match by name (`internal/store/sqlite/queries.sql`).

## What Changes

- A sweep target gets a stable ID (`unmanaged_targets.id`, prefix `utg-`). The store makes it when it creates the target and keeps it through each update.
- A sweep stores the ID of its target in `unmanaged_scans.target_id`. It keeps the name in `unmanaged_scans.target` as a label for people. A state check stores an empty target ID.
- The start check, the cancel at delete and the list of the sweeps of a target match by ID. A name that a live target holds lists the sweeps of that target. A name that no live target holds lists the sweeps of the deleted targets with that name, as history.
- `unmanaged.Target` has an `ID` field and `unmanaged.Scan` has a `TargetID` field. The store sets both and ignores a value that a caller sets.
- The backup holds both new columns in both dialects.

Out of scope: the HTTP surface of the sweeps. Callers still name a target by name.

Upgrade path: none. No tag shipped the old shape, so the baseline of each dialect changes in place (`internal/store/AGENTS.md`).

## ADR check

**ADR 362, decision 1 (owner):** "Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it. A name is a label for people only."
- Effect: a sweep stores the stable ID of its target. Conflict: none.

**ADR 322:** no migration and no compatibility code before the first tag.
- Effect: the baseline changes in place. Conflict: none.

## Open questions

none

Questions considered and answered:

- Does a deleted target keep its sweeps? Yes. The baseline comment says a sweep is history. The sweep keeps the name and the ID, with no foreign key.
- What does `Scans(ns, "aws")` list after the delete and no new target? The sweeps of the deleted targets named `aws`. This keeps the history reachable by name.
