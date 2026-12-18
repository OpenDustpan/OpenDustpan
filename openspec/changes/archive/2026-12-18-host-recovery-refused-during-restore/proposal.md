Issue: #3734.

## Why

**Persona: operator.** Every administrator is lost, and the operator runs
`opendustpan host create-temp-admin` on the host. A restore runs at the same
time. The command prints a person, a token and an expiry and exits 0. When
the restore ends, the temporary administrator is gone: a restore that
replaces the access tables replaces the `principals`, `temp_admins`,
`grants` and `access_tokens` rows with the rows of the backup. The token
that the command printed no longer works, and nothing told the operator.

## What Changes

- `opendustpan host create-temp-admin` refuses while a restore is in the
  state `checking` or `applying`. The error names each running restore and
  the step that helps: "wait until the restore ends, then run the command
  again". The command refuses before its sweep of ended records, so it
  writes nothing.
- `accesstoken.HostIssuer.Recover` refuses with the new sentinel
  `accesstoken.ErrRestoreRunning` before it builds the recovery.
- The store refuses `CreateHostRecovery` with `ErrRestoreRunning` in the
  transaction of the recovery, and writes nothing. The new port
  `accesstoken.RunningRestoreReader` lists the running restores.
  `NewHostIssuer` takes it as a third argument and fails with
  `ErrMissingDependency` without it.
- `docs/guides/host-recovery.md` says that the command refuses during a
  restore, and that a restore that replaces the access tables replaces a
  temporary administrator made before it.

## Evidence

- `internal/store/sqlite/hostrecovery.go` and
  `internal/store/postgres/hostrecovery.go` on main write the recovery
  through `inControlTx` and `runServerAuditTx`. Neither reads the installation
  state or the restores, so a recovery passes during a restore.
- `backup.AccessTables` (`pkg/backup/access_tables.go`) holds
  `principals`, `temp_admins`, `grants` and `access_tokens`. A restore with
  the access tables replaces them with the rows of the backup.

## Decisions

- The command refuses during a running restore, not in each maintenance
  mode. Maintenance mode also holds while a change of the audit chain waits
  for its approval (`maintenance.ErrHeld`). An administrator must give that
  approval, so a refusal in that state could leave no way back. Only a
  restore replaces the access tables.
- A restore counts as running in the states `checking` and `applying`, the
  same set as the guard of the blob deletes (`RunningWork` in
  `queries.sql`). A check-only restore is short, and it is refused too: one
  rule is simpler to explain.
- The refusal of the command writes no audit entry. It is a refusal of the
  command before any write, like its refusal of a person that exists. No
  server call is made.
- A restore that starts after a recovery commits can still replace its
  rows when it replaces the access tables. That is the documented behavior
  of such a restore. The guide says so.

## ADR check

- ADR 38 decision 4: "In maintenance mode, the tool APIs (Pulumi CLI,
  TFE-compatible, inventory) answer 503 ... The installation API and the
  probes stay available." Not owner-tagged. The change adds a refusal of the
  host command during a restore. It does not change the state or the APIs.
  Changed by: ADR 42, 48, 70, 151, 210, 212, 248. None of them names the
  host command (`rg -n "create-temp-admin" docs/adr/0038* docs/adr/0042*
  docs/adr/0048* docs/adr/0070* docs/adr/0151* docs/adr/0210* docs/adr/0212*
  docs/adr/0248*` gives no line).
- ADR 245 decision 15: "`HostStore` keeps only `CreateHostRecovery`." Not
  owner-tagged: the decision carries no "(owner)".
  Changed by: ADR 295 (decision 12), ADR 372 (decision 3); neither changes
  decision 15. The change keeps `HostStore` as it is and adds the read in
  its own port, `RunningRestoreReader`, so decision 15 holds.
- ADR 389 decision 1 (owner): "`temp_admins` is an access table." The
  change relies on it: a restore that replaces the access tables replaces
  `temp_admins`, so a recovery during such a restore is lost. A restore that
  keeps the access tables keeps them. The change does not change either path.
- ADR 70 changes decision 6: the apply step keeps the access tables without
  `server:restore-access`. The change does not change which tables a
  restore keeps.

## Open questions

none. Considered: refuse in each maintenance mode (answered above: no,
the audit-chain hold needs an administrator); an audit entry for the
refusal (answered above: no server call and no write); a running check-only
restore (answered above: refused, one rule).
