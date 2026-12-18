Issue: #4504.

## Why

**Persona: site administrator.** An administrator reads the audit log to see
who tried to reach the notification rows of a namespace. A write of a
notification row with the fence of another live namespace is refused in both
stores. The PostgreSQL store appends one denial entry for the refusal. The
SQLite store returns the same refusal and appends none, so the log of a
SQLite installation has a gap. The same issue asks for three cases that no
test covers.

## What Changes

- The SQLite store appends one denial entry for a fence that names another
  live namespace, in the scope that the fence names, as the PostgreSQL store
  does (`checkFenceID` in `internal/store/sqlite/notifications.go`).
- New test, on both stores: an append with the scope ID of the scope and
  another display name is stored under that ID, and an append with the name
  of the scope and another ID is `notify.ErrInvalid` and stores nothing.
- New test cases, on both stores: a staged backup row whose scope is the name
  of a live namespace is `backup.ErrCorrupt`, for a notification and for a
  subscription.
- New SQLite test: a write with the fence of another live namespace writes
  one denial entry.

## Evidence

- `TestNotificationFenceDenialEntryOfAnotherName` on SQLite fails on main with
  "denial entries = 0, want 1". The same case passes on PostgreSQL.
- The display name never decides a match (`notify.Scope.SameID`), so the
  append case is handled as the spec says: by ID.

## Decisions

- The SQLite function `checkFenceID` takes the shape of the PostgreSQL one. No
  new rule is added.
- The cases sit in the store packages, like the existing denial-entry tests.

## ADR check

ADR 250 decision 5 ("Fail closed. On an error or an unknown value, deny. Write
the denial to the audit log.") applies. It is not owner-tagged for this
point. The change adds a denial entry and removes no guard.

## Open questions

none
