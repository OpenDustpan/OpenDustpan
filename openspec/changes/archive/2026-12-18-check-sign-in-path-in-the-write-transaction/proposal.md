Issue: #5311.

## Why

An administrator of an installation with no identity provider turns the
password sign-in off, or disables the last identity provider, through the
settings API (`PATCH /api/dustpan/v1/settings`) or the provider API
(`PATCH` and `DELETE /api/server/sign-in-providers/{id}`). The handler check
of the lock-out guard reads the providers and the setting in one transaction
and writes in another. Two concurrent changes, for example a PATCH of
`signIn.localPassword.enabled` to `"false"` and a disable of the last
enabled provider, can both pass. Nobody can then sign in to the console, and
an access token cannot give the fresh step that a change back needs.

Two more paths reach the same state with no check: a static value (a flag, a
variable or the configuration file) of `"false"` with no identity provider,
and a restore of a backup that holds `"false"` with no enabled provider. A
restored backup is untrusted input.

User path and errors:

- A settings change that the rule refuses answers 400 with
  `local-user.no-sign-in-path`, writes a denied audit entry and changes
  nothing. The one step that helps: add an identity provider first
  (`POST /api/server/sign-in-providers`).
- A disable or a delete that the rule refuses answers 409 with the same code.
- A read error answers 503 with `local-user.unavailable` (fail closed).
- A start with a static `"false"` and no identity provider stops with an error
  that names `signIn.localPassword.enabled` and the fix: add an identity
  provider to the configuration, or delete the static value.
- A restore of such a backup fails with the text of the rule, changes no live
  data and writes a denied end entry. The fix: add an identity provider to the
  configuration, or restore another backup.

## Problem

- The check and the write are in separate transactions
  (`internal/api/server/settings_localpassword.go`, merged in #5276).
- The start does not check a static `"false"`.
- The restore swap does not check the restored setting and providers.

## Fix boundary

1. One rule in `internal/signinpath` (`Rule`, a `setting.Guard`) with a
   reader port (`Reader`). Each write applies it in its own transaction:
   - the settings change, as a `setting.Guard` that `setting.Change` calls
     after the checks of the edits and before the write;
   - the provider update that disables, the disable and the delete, in the
     transaction of the store, after the write;
   - the restore swap, on the rows that the swap makes live, as corrupt.
   On PostgreSQL, the settings change of the installation and each provider
   write take the advisory lock of the audit scope `@server` first, so the two
   transactions are serial. On SQLite, the write transactions are serial.
2. The start refuses a static `"false"` with no identity provider of the
   configuration and no enabled stored provider, like the lock of the IP
   allowlists, and writes a denied audit entry.
3. The restore stores the text of the rule as its error and writes a denied
   end entry with the rule as its reason.

The handler checks stay as the first layer. An enabled provider counts also
when the server cannot reach it.

## Check

- `go test ./pkg/localuser/ ./pkg/setting/ ./pkg/session/ ./pkg/backup/ ./internal/api/server/`
- `go test -timeout 60m -run 'TestRestoreConformance/.*sign-in_path' ./internal/store/sqlite/ ./internal/store/postgres/`
- `go test -run 'TestRefuseSignInLockout|TestSignInPath' ./pkg/dustpan/`
- A mutation of each guard fails its test.

## ADR check

- ADR 285 decision 1 (owner-tagged: "(owner)"). Quoted: "A change of the SSO
  configuration can change the effective value when the operator did not set
  it. Then the same transaction as the SSO change writes
  `sign-in.local-password-setting-changed`". The change follows the same
  pattern: the rule runs in the transaction of the write. No conflict. Changed
  by: ADR 297 (decisions 5, 17, 19, 20, 21), ADR 301 (extends 1), ADR 312, ADR
  320, ADR 333, ADR 372; none of them changes decision 1. Current rule: this
  ADR, with ADR 297, 301, 312, 320, 333, 372.
- ADR 398 decision 1 (owner-tagged: "(owner, 2026-12-05)"). Quoted: "The
  server does not start with the lock on and no list". The owner decision of
  2026-12-18 on issue #5311 applies the same rule to a static `"false"` with
  no identity provider. Changed by: none. Current rule: this ADR.
- ADR 70 decision 24 (not owner-tagged). Quoted: "The server refuses each
  change that leaves fewer than two working paths, a restore included." The
  change applies a guard of the same kind to a restore. Changed by: ADR 306
  (decisions 24, 25, 26) and ADR 403 (extends 24); neither touches the restore
  part. No conflict.
- ADR 403 decision 4 (owner-tagged: "(owner, 2026-12-05)"). Quoted: "The guard
  of two paths ignores network reach". The rule counts an enabled provider
  also when the server cannot reach it. No conflict. Changed by: none.
- ADR 12: `pkg/setting` stays tool-neutral. The guard is a generic port
  (`setting.Guard`); the rule lives in `pkg/localuser`.

## Open questions

none

Questions considered:

- Does a static `"false"` with an identity provider of the configuration
  start? Yes: the rule passes with a provider of the configuration. Answered by
  the owner decision (refuse only with no identity provider).
- Does a provider that is enabled but cannot sign in count? Yes, ADR 403
  decision 4 (owner).
- Is a refused restore corrupt or a separate state? Corrupt, with an audited
  reason: the issue (owner) and ADR 70 decision 24.
- Must the rule lock rows on PostgreSQL? No: both transactions already take
  the advisory lock of `@server` before they read (`runServerAuditTx`), and
  the conformance case races the two changes on both dialects.
