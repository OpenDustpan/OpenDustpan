Issues: #4181, #4559, #4560.

## Why

**Persona: embedder.** A Go developer calls the quota counter and the sweep
store of the SQL adapters. When an insert fails, the error that comes back
holds the error of the driver in its chain (`*sqlite3.Error` or
`*pgconn.PgError`). The developer can match the driver with `errors.As`, and
the code then depends on one adapter. The rule in `CLAUDE.md` says that
adapters never return driver errors to callers.

The error says what failed (for example "insert sweep target") and keeps the
text of the cause. A caller that needs a decision matches the sentinel of
the port. A database that does not answer keeps its type, so the APIs still
answer 503.

## What Changes

- New `storeerr.Step(step, err)`. It returns an error with the text
  "step: cause text". Its chain holds only a database that does not answer
  (`storeerr.Error`), `context.Canceled` and `context.DeadlineExceeded`.
- The quota adapters use it for the insert of a reservation and for the insert
  of each key (`internal/store/sqlite/quota.go`,
  `internal/store/postgres/quota.go`).
- The sweep adapters use it for each failed query of `unmanaged_scans.go` in
  both dialects. A wrap of a domain error or of an audit append stays as it
  is.
- A new case in the self-service suite: a reservation key that no check
  covers is refused with `quota.ErrInvalid`, and the refusal stores no
  request, reservation or audit entry (the guard of the memory double had no
  test).

## Evidence

- `rg -n 'insert quota reservation|insert key' internal/store/*/quota.go` on
  main shows `%w` of the driver error at the insert sites.
- The mutation check: with the old `fmt.Errorf("...: %w", err)` at the sites,
  `TestQuotaInsertFailuresKeepTheDriverOutOfTheChain` and
  `TestUnmanagedInsertFailuresKeepTheDriverOutOfTheChain` fail on SQLite and
  on PostgreSQL. With the guard of the memory double removed, the new
  self-service case fails.

## Decisions

- The text keeps the text of the driver, as `jobIndexError` does. The log
  and the operator need it. Only the chain is cut.
- The other store files keep their wraps. The change names the files of the
  issues. A later change moves other files to `Step` one area at a time.
- No new sentinel is added. No caller acts on these failures, so no domain
  sentinel is needed. A unique violation of the reservation is already
  `quota.ErrConflict`.

## ADR check

ADR 250 decision 2 ("Encode or contain the value where you use it") and
`CLAUDE.md` (Backend rules, Errors) apply. Neither is owner-tagged for this
point. The change adds a layer and removes none.

## Open questions

none

Questions that were considered: whether the text of the cause stays (yes, as
`jobIndexError` does), and whether a canceled call keeps its sentinel (yes,
`context.Canceled` and `context.DeadlineExceeded` stay in the chain, so a
caller can still stop on them).
