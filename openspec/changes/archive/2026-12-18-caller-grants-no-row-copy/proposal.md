---
version: 1
---

Issue: #2937.

## Why

**Persona: a person who opens "My grants" (`GET /api/dustpan/v1/me/grants`).** Each page reads up to 100 rows. After the member state columns came in, `BenchmarkCallerGrants` (SQLite) allocated 4.9% more objects and 10.4% more bytes for each page (3146 to 3299 allocations, 341359 to 376864 B). The rows carry three more fields (`member_source`, `member_source_id`, `member_suspended`).

Measurement on main (`3ce8086`) shows where the bytes go. The adapter of each store reads the page as `[]db.CallerGrantsRow` and then copies every row into a new `[]db.ReviewGrantsRow` before it maps the rows. The row grew by three fields, so the copy grew with it.

The proposal of the issue, "read the three fields only for the callers that need them", does not apply: the caller-grants page itself returns `memberSource`, `memberSourceId` and `memberSuspended` for each row through a group (`internal/api/server/review.go`, `reviewPageOf`). A read without them changes the API.

## What Changes

- Both store adapters map each caller-grants row in place through a pointer conversion to `*db.ReviewGrantsRow` (the two row types have the same fields), with no copy of the page.
- The mapping of one row moves to `reviewRow`, which the export page and the caller-grants page share. The check of the membership source stays in it, unchanged.

Out of scope: the per-column allocations of the SQLite driver (a `[]byte` and a `string` for each text value). They are most of the allocations of a page, and they grew in the driver, not in this code.

Upgrade path: none. No API or schema change.

## ADR check

No ADR touched: the change is inside two store adapters and keeps the API shape and every check. (`git diff origin/main --stat` lists only `internal/store/sqlite/review.go`, `internal/store/postgres/review.go` and this change.)

## Open questions

none

Questions considered: drop the member fields from the read (refused: the API returns them); store `source` and `source_id` as one value (refused: a schema change for about one allocation for each row, and the API returns them as two fields).
