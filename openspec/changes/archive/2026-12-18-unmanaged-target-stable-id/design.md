## Context

A sweep matched its target by name. A name is a label, and a person can delete a target and make a new one with the same name.

## Decisions

1. **Stable ID on the target.** `unmanaged_targets.id` is `UNIQUE`. The primary key `(namespace_id, name)` stays, so a name is still unique among the live targets of a namespace. `CreateTarget` makes the ID. `UpdateTarget` never changes it.
2. **Target ID on the sweep.** `unmanaged_scans.target_id` has no foreign key, because a sweep outlives its target. `StartScan` reads the live target by name in its transaction and stores the ID of that row. The value of the caller is dropped.
3. **Match by ID.** `CountOpenUnmanagedScansOfTarget` and `CancelUnmanagedScansOfTarget` take the ID. `DeleteUnmanagedTarget` returns the ID of the row that it deletes, so the cancel uses the same row.
4. **List by name.** `ListUnmanagedScans` still takes a name. A live target of that name gives its ID. When no live target has the name, the query returns the sweeps with that name whose target no longer exists.
5. **Stored row check.** `unmanagedstore` refuses a target without an ID, a cloud sweep without a target ID and a state check with one.

## Risks

- A restored backup can hold a sweep whose target ID names no target. The sweep is history and is served.
