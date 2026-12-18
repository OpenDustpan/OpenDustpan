Issue: #4776.

## Why

**Persona: operator.** An operator restores a backup file with
`opendustpan restore` or `POST /api/server/restores`. The backup file is
untrusted input: a person who can write to the backup storage can change it.
Today, a restore checks the shape of each audit row, but not its `hash` or
its `prev_hash` link. A backup with a changed audit row restores with no
error, and the restored log hides the change until a later chain check.

Evidence on main:

- `rg -n "ComputeHash|ComputeStoredHash|NewChainWalk" internal/store/sqlite/backup*.go internal/store/postgres/backup*.go`
  gives no output: no restore code computes a hash or walks a chain.
- The restore checks are per-row shape checks and SQL count checks:
  `checkStagedRows` (SQLite) and `checkStaged` (PostgreSQL).

## What Changes

- The restore walks the hash chain of each scope of the staged
  `audit_entries` table before the swap, with the walk of the live chain
  check (`audit.ChainWalk`). A changed field, a changed hash, a broken
  `prev_hash` link, a removed row and a row below sequence 1 each refuse the
  restore with `backup.ErrCorrupt`. The error names the scope and the
  sequence. No live row changes.
- A backup does not carry the record of the chain (ADR 64 decision 3). The
  check takes the state from the staged log: the newest set-chain entry of
  the scope `@server`. Only a hashed change to off makes a scope without a
  chain valid, and only for a scope whose first entry comes after that
  change. In every other case, each scope must hold a chain.
- After the last entry, the check does not compare the end of a scope with
  the state. The server already does that comparison after the swap (ADR 64
  decision 11), and a backup can come from an installation whose chain
  migration had not ended.

Fix boundary: the two staged checks and two helpers in `pkg/audit`. No API,
CLI, schema or wire change. The restore docs gain one paragraph.

Check: a hostile table for each dialect (altered field, altered time,
altered changes text, altered hash, broken link, removed row, removed hash,
a scope without a chain, a row below sequence 1, a partial agent block), a
restore-level test for each dialect, and unit tests of the two helpers.

## ADR check

- ADR 64 decision 3: "The table is bookkeeping of the installation, like
  `schema_migrations`: a backup does not carry it." The check reads no
  record from the backup. It derives the state from the staged log. Not
  owner-tagged. Changed by: ADR 72 decisions 6, 8 and 10; ADR 210 (current
  rule: `docs/adr/INDEX.md` line of ADR 64). No conflict.
- ADR 64 decision 11: "A restore keeps the state of the target. After the
  swap, the server compares the restored log with the stored state." The
  check keeps this comparison and does not repeat it. No conflict.
- ADR 64, consequences: "A restore trusts the audit log in the backup." This
  is a consequence of the decisions, not a decision. The check makes a
  restore trust the log less. It adds no rule that a decision refuses.
- ADR 250 (defense in depth): the staged check is one more layer. The chain
  check after the swap stays.

## Open questions

none

Considered:

- Which record does the check use? Answered by ADR 64 decision 3: the
  backup has none, so the staged log gives the state.
- Must a scope end in the state of the target? No: ADR 64 decision 11 gives
  that comparison to the server after the swap.
- Can the check see removed rows at the end of a scope? No: a chain cannot
  prove its own last entry. ADR 64 names signed checkpoints for that case.
