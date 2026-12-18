Issue: #3881.

## Why

**Persona: operator.** An operator restores a backup with
`server:restore-access`. The restore replaces the access tables with the
rows of the backup. The table `temp_admins` has no foreign key to
`principals` in either baseline, so a backup with a `temp_admins` row whose
principal is not in the backup restores without a refusal. The row is a
grant of authority for a principal that does not exist. It breaks the
fail-closed rule, and ADR 389 says that "the foreign key holds" when the
restore takes the rows and the principals from one backup.

## What Changes

- The baseline of each dialect adds the foreign key
  `temp_admins.principal_id` to `principals (id)` (edited in place, no
  migration, as ADR 322 says).
- A restore that replaces the access tables refuses a backup with a
  dangling `temp_admins` row. SQLite refuses it in `checkForeignKeys` of the
  staged database (`backup.ErrCorrupt`). PostgreSQL replays the baseline in
  the staging schema, so the foreign key refuses the load.
- The comment of `backup.TableTempAdmins` says that the row has a foreign key.

## Evidence

- `rg -n 'temp_admins' internal/store/*/migrations/0168_baseline.sql` on main
  shows `temp_admins_pkey` and no `REFERENCES` clause.
- New tests on both dialects insert a dangling row and expect a foreign key
  failure. The SQLite staged check test expects `backup.ErrCorrupt` that
  names `temp_admins`.
- Other access tables name a principal with a foreign key, for example
  `person_preferences` and `sessions`. The restore already handles them.

## Decisions

- The first option of the issue (the foreign key) is the fix. A staged check
  would add a second rule that the schema can state. ADR 322 allows the edit
  of the baseline.
- ADR 389 needs no erratum: its text says that the foreign key holds, and
  with this change it does.
- The kept path (`KeepAccessTables`) is not affected. It keeps the live rows
  and the live principals.

## ADR check

- ADR 322 ("each dialect has one migration file, the baseline") applies: the
  change edits the baseline in place and adds no numbered migration.
- ADR 389 decision 3 ("It takes the principals that the rows name from the
  same backup. So the foreign key holds.") applies. Neither ADR is
  contradicted.

## Open questions

none
