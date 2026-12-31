---
version: 21
---

Issue: none. The PM directed this change; no issue exists.

## Owner decision of 31 December 2026

The owner approved separate exceptions for startup and restore for lost
encryption keys (`#5548`, 31 December 2026). The default stays refusal. ADR
151 decision 9 and ADR 217 are amended narrowly. The exact limits:

- Startup requires an exact lost key ID in the startup configuration. A
  stored record from an earlier start or a restore does not replace it.
- Restore requires a separate explicit selection for each restore, after a
  preview of the counts. A selection from startup or from an earlier restore
  does not count.
- The server audits the loss, marks unreadable items and prohibits replay.
- Only proven historical event logs, obsolete plans and job logs qualify. A
  key kind or a content label alone is insufficient.
- The server never waives a missing key that protects state, secrets, an
  active plan, installation or namespace data keys, unknown material, or
  mixed uses.
- Required retained evidence needs an independently readable copy, or the
  exception remains blocked.
- The server never treats loss as authorized deletion.

The change `missing-key-encryption-keys` holds the startup setting, the
restore preview and selection, and the proof. This change holds the
amendment for a missing or damaged key blob of a marked item key (Q-5),
under the same limits.

## Why

**Persona: operator.** An operator replaces the key-encryption key of the installation after a leak or on a schedule. Main fixes the form of the wrapper ID so that a later rewrap can rotate the key, but no rewrap exists. A database that holds keys under two wrapper IDs is refused at start, and the refusal text names a rewrap command that does not exist. Today the operator can replace the key only with a database edit.

The user path this change must make work (every step is decided, owner, 2026-11-20):

1. **Docs page.** The operator reads the rotation page `docs/guides/key-rotation.md`. It lists what the operator needs, the sign-in over the API and the order of the steps.
2. **Server start.** The operator starts each server process with the new key in `DUSTPAN_KEY_ENCRYPTION_KEY` (or `DUSTPAN_KEY_ENCRYPTION_KEY_FILE`) and the old key in `DUSTPAN_KEY_ENCRYPTION_KEY_OLD` (or `DUSTPAN_KEY_ENCRYPTION_KEY_OLD_FILE`). Each process writes the wrapper IDs that it holds in its instance row.
3. **API.** A site administrator signs in with a local-user password over the API, reads the CSRF value of the session, and runs the check of all records (`opendustpan key-rotation check`), then starts the rotation with the session cookie, the CSRF header and the `Origin` header (owner, 2026-11-20, round 2). The administrator watches the progress with `opendustpan key-rotation status`. The commands `key-rotation start` and `key-rotation finish` send no request and print this path and the docs page.
4. **API and CLI.** The site administrator resumes a rotation that stopped. When a record does not open with any key, the administrator stages the right key, or excludes that record by its ID with a reason (lead, 2026-12-21).
5. **API.** The site administrator, with a fresh authentication step, finishes the rotation when no record wraps under the old key.
6. **Server start.** The operator removes the old key and starts each server process with the new key alone.

A rotation only moves forward: start, resume, finish (owner, 2026-11-20, round 2). To go back to the old key, finish, then start a rotation in the other direction.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Start of the server with one key while a rotation is active and a record needs the other key. | The server refuses to start, names both key settings, the rotation state and the number of records for each family. | `opendustpan serve` with both keys staged |
| Start of the server with the old key still staged after finish. | The server refuses to start, names `DUSTPAN_KEY_ENCRYPTION_KEY_OLD` and `DUSTPAN_KEY_ENCRYPTION_KEY_OLD_FILE` and the one variable to remove (owner, 2026-11-20, round 2). | `opendustpan serve` with the new key alone |
| Start of a rotation from a process that holds no old key. | 409 with the code `key-rotation.old-key-missing`; the text names `DUSTPAN_KEY_ENCRYPTION_KEY_OLD`. | `opendustpan serve` with the old key staged |
| Start or finish while a running instance does not hold both wrapper IDs. | 409 with the code `key-rotation.instance-lacks-key`; the text names the instance ID. | Restart that instance with both keys, or `DELETE /api/server/instances/{id}` for a row of a process that is gone |
| Start while a backup runs. | 409 with the code `key-rotation.backup-running`. | Wait for the backup, then repeat the start |
| Start while a restore runs. | 409 with the code `key-rotation.restore-running`. | Wait for the restore, then repeat the start |
| Start or finish while a long write holds the rotation row. | 409 with the code `key-rotation.writes-running` after 5 seconds. | Repeat the call |
| Backup or restore while a rotation is active. | 409 with the NEW code `backup.key-rotation-active` or the NEW code `restore.key-rotation-active`. | `opendustpan key-rotation status` |
| Start or finish with an access token. | 403 with the code `mfa.fresh-step-required`. | Sign in over the API as the docs page shows, and repeat the call |
| Finish while a record still holds the old key, or a blob delete is pending. | 409 with the code `key-rotation.incomplete` and the count for each family. | `opendustpan key-rotation resume` |
| Resume while a pass is pending or runs. | 409 with the code `key-rotation.claimed`. | `opendustpan key-rotation status` |
| Start with no clean check of the last 24 hours. | 409 with the code `key-rotation.check-needed`. | `opendustpan key-rotation check` |
| Start or pass with a record that does not open. | 409 with the code `key-rotation.records-unreadable`, or a failed pass, with the list of the records. | Stage the right key, or `opendustpan key-rotation exclude` |
| Exclusion of a record that opens, or while the storage does not answer. | 409 with the code `key-exclusion.readable`, or 503 with the code `key-exclusion.storage`. | `opendustpan key-rotation check` |
| Start of the server with the old key alone after finish. | Unchanged on main: the server refuses to start and names `DUSTPAN_KEY_ENCRYPTION_KEY`. | `opendustpan serve` with the new key |

Evidence for the claims above:

- Main refuses a database that holds keys under more than one wrapper ID, and the text names a rewrap command that does not exist. Proof: `pkg/secret/secret.go:231 (func checkWrapperIDs)` and the test `TestCheckWrapper` at `pkg/secret/builtin_test.go:209 (func TestCheckWrapper)`, subtest "a half-rotated store is refused".
- Main has no rewrap path. Proof: `rg -i rewrap --glob '*.go'` over non-test files on main names only comments and the error text above. No store method updates a stored wrapper ID.
- Main has no rotation table. Proof: the baseline `internal/store/sqlite/migrations/0168_baseline.sql` and the PostgreSQL baseline hold no such table. The five tables with a `wrapper_id` column are `secret_keys` (column at line 74), `session_keys` (line 501), `installation_secret_keys` (line 604), `idempotency_server_key` (line 1204) and `item_keys` (line 1403) in the SQLite baseline. The section "The records that the key-encryption key wraps" proves the list.
- Main has no record of the wrapper IDs that a running process holds. Proof: `instance_versions` in the SQLite baseline (`CREATE TABLE` at line 1512) holds `id`, `binary_version` and `started_at_ms` only.

## What Changes

Specified now (every part is decided; owner decisions are marked "(owner, 2026-11-20)"; a rule that the reviewer of this change prescribed is marked "(reviewer-prescribed)"):

- NEW rotation record in SQL, one row for each rotation, with the states `started` and `finished`, in the baseline of each dialect. NEW table of the pending blob deletes of a rotation. NEW table of the wrapper IDs of each instance row.
- NEW `keyrotation.Rotating` in `internal/keyrotation`: a `Wrapper` that wraps under one key by a rule of the stored rotation state and opens a record by its stored wrapper ID, and NEW function `secret.Holds(wrapper, id)`, used by the places that compare a stored wrapper ID with the ID of the wrapper (the data key open, the two start checks, the idempotency key open and the restore check).
- NEW singleton row `key_rotation_state` (always present, with a generation) and NEW write fence: each write of a wrapped record reads that row in its own transaction (`FOR SHARE` on PostgreSQL, the write lock on SQLite) and fails when its generation is stale, or when its wrapper ID is not the new ID while a rotation is started; start and finish take the row `FOR UPDATE` (reviewer-prescribed; round 3).
- NEW page cursors that carry the wrapper ID, so the list routes keep working while both keys are staged (round 3), behind the NEW narrow port `secret.CursorSealer` (seal and open only), so the list handlers never hold a `secret.Wrapper` (round 4).
- NEW rewrap of the five families that the key-encryption key wraps directly: the data keys (`secret_keys`), the installation data keys (`installation_secret_keys`, which seal the sign-in secrets and the other values of `@server`), the item keys (`item_keys` and their blobs), the session key versions (`session_keys`, also the retired ones) and the idempotency server key. Run as a durable operation. The old item key blob is deleted from a stored list of pending deletes, so a crash leaves no blob behind (reviewer-prescribed).
- NEW start-up check with a table of cases (design decision 10): both keys while a rotation is active, the new key alone after finish, a refusal when the old key is still staged after finish, and a count of the wrapper IDs of all five families. Main counts two of them. A missing item key ID refuses the start under the owner-approved narrow exception of 31 December 2026: only with the exact ID in the startup configuration and only when the proof shows proven historical event logs, obsolete plans and job logs; never state, secrets, active plans, installation or namespace data keys, unknown material or mixed uses; required retained evidence needs an independently readable copy; the loss is audited, the items are marked unreadable, replay is prohibited and loss is never deletion (design decision 10, change `missing-key-encryption-keys`).
- NEW audit entries of kind `change` in the scope `@server` for start, resume, finish and for each record that the rewrap cannot open, with the actor and the wrapper IDs.
- A backup is refused while a rotation is active, and a restore is refused while a rotation is active (reviewer-prescribed). A restore needs a key for every wrapper ID of the manifest. A rotation start is refused while a restore runs.
- NEW installation action `installation:rotate-key-encryption-key` (constant `ActionInstallationRotateKeyEncryptionKey`), held by the site administrator only, and a fresh authentication step on start and finish (owner, 2026-11-20, question 1). The name follows `installation:store-check` and `installation:read-gates` at `pkg/identity/identity.go:271` and `pkg/identity/identity.go:275`. The service checks the action itself, with the principal and the authorizer (reviewer-prescribed). A row for it in the table of ADR 216 decision 3 is a task.
- NEW source of the old key: `DUSTPAN_KEY_ENCRYPTION_KEY_OLD` and `DUSTPAN_KEY_ENCRYPTION_KEY_OLD_FILE`, with the rules of the current key. The two variables together are refused. Both are sensitive. The new key writes. The old key only reads (owner, 2026-11-20, question 2).
- NEW warning at the start of a rotation about each kept backup that needs two keys, and NEW warning at the start of a server about item keys that it cannot open.
- NEW durable check of every record before a start, and NEW exclusion of named records that the server proves unreadable (lead, 2026-12-21), with two routes each and the commands `check`, `exclusions` and `exclude`.
- NEW REST API under `/api/dustpan/v1/key-rotations` with five routes (start, list, show, resume, finish) and NEW CLI command group `opendustpan key-rotation` with `status`, `resume`, `start` and `finish` (owner, 2026-11-20, question 3 and round 2). Each route declares its action and its object.
- NEW docs page `docs/guides/key-rotation.md` and an e2e step with the real binary and the real CLIs. The page also says that old wraps stay in the database history and in backups.
- The rewrap deletes old item key blobs in the live store only. It never deletes them in a backup target (owner, 2026-11-20, question 4).

Out of scope:

- Tagging or publishing a release.
- Rotation of customer keys in a KMS and of namespace keys. Main has neither a customer key nor a namespace key version, so the data keys and the item keys are wrapped by the key-encryption key directly.
- Change of data key or item key values.
- A console screen for the rotation. The API is complete without it, and the console screen is not a dependency (owner, 2026-11-20, round 2). The console lives in `OpenDustpan/console` and gets its own change.
- A CLI flow that gets a fresh authentication step.
- An abort of a rotation (owner, 2026-11-20, round 2).
- A KMS source for the old key. ADR 238 decision 1 says "or a KMS key-encryption key when that setting exists", and no such setting exists on main.

- An item key under a key that nobody holds: the refusal at start, the setting that accepts an exact lost key ID and the restore preview and selection that accepts it are in the change `missing-key-encryption-keys`, under the owner-approved limits of 31 December 2026. This change is safe without it: the start of a rotation refuses such a record as a third ID. Before that change lands, an installation with one item key under a lost key cannot rotate its key at all. After it lands, only a lost key that passes the owner-approved proof can be accepted; anything else still blocks the rotation.

Depends on:

- Pull request #5592, which checks the wrapper IDs of the staged records of a restore.

## Usability

Where the path still costs the person time or surprises them:

- The server names the rotation state and both wrapper IDs in each start refusal, so the operator sees which key is missing.
- Finish says plainly that the old key is safe to remove only after it succeeds. Before that, both keys are needed. After finish, a process that still holds the old key does not start, and the text names the variable to remove.
- The fresh authentication step is a cost. An access token never gives it, so start and finish answer 403 `mfa.fresh-step-required` for a CLI that holds a token alone. The person signs in over the API: `POST /api/dustpan/v1/sign-in/password` answers a session cookie, `GET /api/server/session` answers the CSRF value, and each call to start or finish sends the cookie, the `X-Dustpan-Csrf` header and an `Origin` header that equals the public URL (owner, 2026-11-20, round 2). The docs page shows each request, in the form of `docs/guides/console-sign-in.md` (section "What you need", line 8) and `docs/guides/first-administrator.md` (line 72, the CSRF read); `docs/guides/connect-github.md` (line 83) has one too. The commands `key-rotation start` and `key-rotation finish` send no request and print this path and the docs page. The commands `status` and `resume` call the API.
- A backup and a restore stop while a rotation is active. The window is the time of the rewrap. The docs page says to make a backup before the start and another after the finish.
- Old wraps stay in the database history (dead tuples, free pages, the write-ahead log) and in each backup. The docs page says this, so the operator does not treat a rotation as the end of a leaked key. A leaked old key still opens a copy of the database made before the finish.

## The records that the key-encryption key wraps

This list is the base of the change: a record that the rotation misses is lost when the operator removes the old key. Main at `6726d8f8b` has five families of records that the key-encryption key wraps directly.

| Family | Table | Where the wrapped bytes are | Wraps | Opens |
| --- | --- | --- | --- | --- |
| Data keys | `secret_keys` | the row | `pkg/secret/secret.go` (method `createKey`) | `pkg/secret/envelope.go` (func `unwrapKey`), `pkg/secret/secret.go` (func `OpenKey`) |
| Installation data keys | `installation_secret_keys` | the row | `pkg/secret/installation.go` (method `createKey`) | `unwrapKey`, `pkg/secret/installation.go` (func `OpenInstallationKey`) |
| Item keys | `item_keys` | one blob for each record that is not shredded | `pkg/secret/itemsealer.go` (method `createItemKey`) | `unwrapKey` |
| Session key versions | `session_keys` | the row, also of a retired version | `internal/sessionkeysvc/keyring.go` (method `addKey`) | `internal/sessionkeysvc/keyring.go` (method `unwrap`) |
| Idempotency server key | `idempotency_server_key` | the row | `internal/store/codec/idempotency.go` (method `writeNewRow`) | `internal/store/codec/idempotency.go` (method `open`) |

Two searches prove the list. The first one finds each stored wrapper ID:

```text
$ awk '/^CREATE TABLE/{t=$3} /^ +wrapper_id /{print t}' internal/store/sqlite/migrations/0168_baseline.sql
secret_keys
session_keys
installation_secret_keys
idempotency_server_key
item_keys
$ awk '/^CREATE TABLE/{t=$3} /^ +wrapper_id /{print t}' internal/store/postgres/migrations/0168_baseline.sql
idempotency_server_key
installation_secret_keys
item_keys
secret_keys
session_keys
```

The second one finds each call of the wrapper outside tests and conformance suites:

```text
$ rg -n --sort path '\.(Wrap|Unwrap)\(ctx' --glob '*.go' --glob '!*_test.go' pkg internal cmd | rg -v 'test/'
pkg/secret/envelope.go:28:wrapped, err := wrapper.Wrap(ctx, key, aad)
pkg/secret/envelope.go:60:key, err := wrapper.Unwrap(ctx, stored.ciphertext, aad)
pkg/secret/installation.go:256:key, err := wrapper.Unwrap(ctx, k.Ciphertext, installationAAD(k.Scope.ID))
pkg/secret/secret.go:265:key, err := wrapper.Unwrap(ctx, k.Ciphertext, k.Scope.aad())
internal/api/jobs/list.go:216:sealed, err := h.cursors.Wrap(ctx, []byte(after), cursorAAD(ns, fingerprint))
internal/api/jobs/list.go:238:plain, err := h.cursors.Unwrap(ctx, sealed, cursorAAD(ns, fingerprint))
internal/api/server/namespaces.go:471:sealed, err := h.cursors.Wrap(ctx, []byte(after), namespaceCursorAAD(fingerprint))
internal/api/server/namespaces.go:496:plain, err := h.cursors.Unwrap(ctx, sealed, namespaceCursorAAD(fingerprint))
internal/sessionkeysvc/keyring.go:658:key, err := r.wrapper.Unwrap(ctx, w.Ciphertext, wrapAAD(w.ID))
internal/sessionkeysvc/keyring.go:689:wrapped, err := r.wrapper.Wrap(ctx, key, wrapAAD(id))
internal/store/codec/idempotency.go:326:key, err := k.wrapper.Unwrap(ctx, row.WrappedKey, []byte(idempotencyKeyAAD))
internal/store/codec/idempotency.go:360:wrapped, err := k.wrapper.Wrap(ctx, fresh, []byte(idempotencyKeyAAD))
```

**Item keys exist on each live installation.** Version 18 said that no caller on main makes an item key. That was wrong. A search for a call `NewItemKey(` finds none, because the callers pass the method as a value:

```text
$ rg -n --sort path 'NewKey: .*\.NewItemKey' pkg internal --glob '*.go' --glob '!*_test.go'
pkg/job/artifactstore.go:133:		NewKey: a.sealer.NewItemKey,
pkg/job/planparts.go:144:		NewKey: r.sealer.NewItemKey,
pkg/job/recorder.go:337:		NewKey: r.sealer.NewItemKey,
pkg/job/recorder.go:834:		NewKey: r.sealer.NewItemKey,
pkg/stack/updates.go:506:	key := UpdateKey{NewKey: s.sealer.NewItemKey}
```

So each Pulumi update, each stored plan and each job log has an item key, and an installation can hold many of them. An item key opens the events of the update, the plan or the log. No checkpoint and no OpenTofu state on main needs one: a data key seals the OpenTofu state. Each step of this change that touches item keys gives its cost (design decisions 2, 8 and 20).

`wrapNewKey` and `unwrapKey` in `pkg/secret/envelope.go` serve the first three families. The two list handlers wrap a page cursor, which no table holds. So no sixth caller exists. The schema has more columns with sealed values (for example in `issuer_keys`, `notification_sink_secrets` and `mfa_totp_factors`). The search shows that no code gives them to the wrapper of the key-encryption key: a value there is sealed with a data key, or no code on main writes it. A new caller of `Wrap` for a stored value needs a new family.

A purpose key (ADR 420) comes from a session key version in memory. A rewrap changes no key value, so each purpose key stays the same.

Three other places hold a wrapper ID and no wrapped key: the manifest of a backup (`wrapperIds`), the checkpoint of a running restore (`pkg/backup/restore_steps.go`) and the staging tables of a restore. Design decision 9 covers them.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The start check lists the stored wrapper IDs of `secret_keys` and refuses a key that is not the only one. (`pkg/secret/secret.go:216 (func CheckWrapper)`)
- The comparison of wrapper IDs: each stored ID must equal the `ID` of the wrapper. The error says "no command rewraps a database yet". (`pkg/secret/secret.go:231 (func checkWrapperIDs)`)
- The same check for the installation data keys. (`pkg/secret/installation.go:230 (func CheckInstallationWrapper)`)
- The start does not check the wrapper IDs of the item keys, of the session key versions or of the idempotency key. ADR 151 decision 9 asks for the item keys. The session key ring loads after the check, and it stops the start when a version that is not retired does not unwrap. It compares no wrapper ID: it asks the wrapper to open the bytes. (`pkg/dustpan/start.go` (method `startSteps`), `internal/sessionkeysvc/keyring.go` (method `unwrap`))
- The ring lists only versions that are not retired. A retired version keeps its row and its wrapped bytes: the retire is an update of `retired_at_ms`. (`internal/store/sqlite/queries.sql`, the `UPDATE session_keys` query)
- The ring adds a version in the background: after the period, at the seal count and after a restore. So it is a write path of the fence. (`internal/sessionkeysvc/keyring.go` (method `addKey`))
- The item key open compares the wrapper ID two times: in `unwrapKey`, and before it as a second layer. (`pkg/secret/itemsealer.go`, the comparison with `rec.WrapperID`)
- A backup leaves out `session_keys`, `idempotency_server_key` and `idempotency_records`, and a restore leaves them empty. The server makes new keys after the swap. (`pkg/backup/coverage.go` (var `EmptiedTables`))
- The manifest of a backup lists the wrapper IDs of the data keys, the installation data keys and the item keys on SQLite. On PostgreSQL it lists the first two only, so a restore of a PostgreSQL backup does not see an item key under another ID. Pull request #5592 corrects this. (`internal/store/sqlite/backup.go`, the `wrapper_id` union; `internal/store/postgres/queries.sql`, the query `BackupWrapperIDs`)
- Opening a data key refuses a stored wrapper ID that is not the `ID` of the wrapper before it calls the wrapper. (`pkg/secret/envelope.go:48 (func unwrapKey)`, the comparison at line 55)
- A new data key is wrapped by the one wrapper of the service. (`pkg/secret/envelope.go:14 (func wrapNewKey)`)
- The AAD of a wrapped key binds the scope, not the wrapper ID. The built-in wrapper seals with a random nonce and the AAD, and a wrong key fails with `ErrDecrypt`. (`pkg/secret/builtin.go:73 (method Wrap)`, `pkg/secret/builtin.go:85 (method Unwrap)`)
- The idempotency server key compares its stored wrapper ID with the `ID` of the wrapper in the same way, and a key that this process cannot open is replaced and the replay records are deleted. (`internal/store/codec/idempotency.go:197 (method Resolve)`, `internal/store/codec/idempotency.go:266 (method reset)`, `internal/store/codec/idempotency.go:320 (method open)`)
- The server runs the check of the data keys and of the installation data keys at start. It does not read `ListItemKeyWrapperIDs`. The instance row is written before the key check. (`pkg/dustpan/dustpan.go:3143 (func startUp)`, which calls `registerInstance` and then `secret.CheckWrapper` at line 3154; `pkg/secret/itemkey.go:243 (method ListItemKeyWrapperIDs)`)
- An item key record holds its wrapper ID and the name of its blob. `NewKey` makes the blob key of one write, and its comment names the rewrap to a new version, but no code rewraps an item key. (`pkg/secret/itemkey.go:199 (type ItemKey)`, `pkg/secret/itemkeyblob.go:253 (method NewKey)`)
- The key-encryption key comes from one variable or one file, and the variable is cleared from the environment after the read. When both are set, the value wins and the file is ignored. (`cmd/opendustpan/main.go:2151 (func loadKeyEncryptionKey)`, clear at `cmd/opendustpan/main.go:2157`, `cmd/opendustpan/main.go:2169 (func loadKeyEncryptionKeyFrom)`; the direct wrapper path clears at `cmd/opendustpan/main.go:1076 (func directKeyWrapper)`)
- The key file is checked with `os.Stat` and then read with `os.ReadFile`, which follows a symbolic link. (`cmd/opendustpan/main.go:2199 (func readKeyFile)`)
- The server clears the variables of the settings that are marked sensitive, and each secret variable that no setting declares. (`cmd/opendustpan/envclear.go:22 (func clearSensitiveEnv)`, `internal/cli/setting.go:395 (func SensitiveEnvs)`; the setting `DUSTPAN_KEY_ENCRYPTION_KEY` is in `internal/cli/settings.go`)
- A restore proves that the one wrapper names one of the wrapper IDs of the manifest. A manifest with two IDs passes when the wrapper holds only one of them. (`pkg/backup/staging.go:295 (method run of backupKeyCheck)`, the comparison at line 306)
- A backup starts in `begin`, and a restore starts in `Start` with `admitStart`. Neither reads a rotation state. (`pkg/backup/service.go:728 (method begin)`, `pkg/backup/service.go:391 (method Start)`, `pkg/backup/restore_service.go:528 (method admitStart)`)
- The instance version row holds the ID, the binary version and the start time. It is no liveness lease: a process that dies leaves its row, and an administrator removes it with `DELETE /api/server/instances/{id}`. (`pkg/installation/instances.go:33 (type Instance; its comment says "leaves its row")`, `pkg/dustpan/instances.go:107 (method registerInstance)`, `internal/api/server/instances.go:32`)
- Durable operations with a claim, ordered steps and resume exist. (`pkg/durable/durable.go:1 (package durable)`, `pkg/backup/restore_operation.go:255 (const RestoreOperationKind)`)
- The server audit scope takes an entry through `AppendServer`, and the kind `change` exists. `AppendServer` of SQLite opens its own transaction. The method `inAuditedTx` writes a change and its entry in one transaction. (`pkg/audit/audit.go:838 (method AppendServer)`, `pkg/audit/audit.go:54 (const KindChange)`, `internal/store/sqlite/audit.go:133 (method AppendServer)`, `internal/store/sqlite/audit.go:158 (method inAuditedTx)`, `internal/store/postgres/audit.go:215 (method inAuditedTx)`)
- A service can take the caller and the authorizer, check the action at the point of use and return a sentinel for a denial. (`internal/trustrulesvc/service.go:548 (method authorizeCreate)`, `pkg/identity/identity.go:1212 (type Authorizer)`)
- The installation actions are `server:*`, with `installation:store-check` and `installation:read-gates` as the two `installation:*` constants. No action for the key-encryption key exists. (`pkg/identity/identity.go:271 (const ActionInstallationStoreCheck)`, `pkg/identity/identity.go:275 (const ActionInstallationReadGates)`)
- Only the site administrator holds the actions in `siteOnlyActions`, which are in the administration family and are removed from the account administrator. (`pkg/access/roles.go:282 (func siteOnlyActions)`, `pkg/access/access.go:185` for the family of `server:manage-sign-in`)
- A write that needs a fresh authentication is wrapped by `Handler.fresh` or by `Handler.freshAlways`. `fresh` asks for no step while the setting `freshAuthEnabled` is off, which is its default (ADR 385), and then an access token passes. `freshAlways` reads no setting: a request with an access token always answers 403 `mfa.fresh-step-required`. (`internal/api/server/freshness.go:341 (method fresh)`, `internal/api/server/freshness.go:153 (func requireFresh)`; first use: `internal/api/server/audit_chain.go:92`; `freshAlways` at `internal/api/server/freshness.go:369`, used by the passkey routes and the local-user reset)
- A route row declares method, path, scope, actions, resolver and handler; the store check routes are the model. (`internal/api/server/store_checks.go:126 (func row)`, operation labels at `internal/api/server/operations_storecheck.go:15`)
- A command can be a client that sends nothing: the audit chain approve command. A client command takes `Settings: SettingsFor("server", "ca-file", "allow-tls12")`. (`internal/cli/audit_chain.go:17 (func AuditChainApproveCommand)`, `internal/cli/store_check.go:11`, command table `cmd/opendustpan/commands.go:36`)
- The password sign-in answers a session cookie, and `GET /api/server/session` answers the CSRF value. (`internal/api/server/localusers.go:45 (const localSignInPath)`, `internal/api/server/signin.go:47 (const sessionPath)`, `docs/guides/local-users.md` section "Sign in")
- The upgrade check always answers that a key-encryption key exists. (`internal/api/server/upgrade.go:92`; test `internal/api/server/upgrade_test.go:404 (func TestUpgradeCheckAnswersKeyEncryptionKey)`)

Differences from the earlier text of this change: the earlier draft rewrapped "namespace key versions", which main does not have; it named the tests at wrong lines; it needed a rotation route that the audit of main showed was not decided; and it let the new key arrive in a running process, which cannot read a changed environment (the variable is cleared at start, `cmd/opendustpan/main.go:2157`). This version reads both keys at the start of the process.

## Owner decisions (owner, 2026-11-20)

- **Question 1: the action (owner, 2026-11-20).** A NEW installation action, held by the site administrator only, that needs a fresh authentication step. Name: `installation:rotate-key-encryption-key`, in the area `installation:` as ADR 210 decision 7 and the constants at `pkg/identity/identity.go:271` and `pkg/identity/identity.go:275` show. Its object is `ServerObject`. It joins the administration family and `siteOnlyActions` (`pkg/access/roles.go:282`), so the account administrator and the operator do not hold it. One action covers start, show, resume and finish. The fresh step applies to start and finish. Resume and show need the action only, because resume runs batches of a rotation that the administrator already started and show reads.
- **Question 2: the old key (owner, 2026-11-20).** `DUSTPAN_KEY_ENCRYPTION_KEY_OLD` and `DUSTPAN_KEY_ENCRYPTION_KEY_OLD_FILE`, with the same format, file mode rule and clear rule as ADR 23 decision 1. The process builds `Rotating` when it holds the old key, with the new key as the writer and the old key as the reader only.
- **Question 3: API and CLI (owner, 2026-11-20).** A REST API and a CLI command. The command is a client of the API (ADR 17, ADR 39).
- **Question 4: backup targets (owner, 2026-11-20).** The rewrap does not delete old item key blobs in a backup target. A restore of an older backup needs the old key (ADR 217 decision 21), and retention removes old backups.
- **Round 2, reach without the console (owner, 2026-11-20, "Yes as recommended").** Document the API path: a local-user password sign-in gives a console session with a CSRF value, and the call to start or finish sends the cookie, the CSRF header and `Origin`, as in `docs/guides/console-sign-in.md` "What you need" and `docs/guides/first-administrator.md`. No new CLI flow for a fresh step. The CLI `start` and `finish` print that path and the docs page. The console screen comes later and is not a dependency.
- **Round 2, abort (owner, 2026-11-20, "Yes as recommended").** Remove abort. A rotation only moves forward: start, resume, finish. To go back, finish, then start a rotation in the other direction.
- **Round 2, old key held after finish (owner, 2026-11-20, "Yes as recommended").** The server refuses to start. The error names the variable to remove and one command. There is no warning.

## Reviewer-prescribed rules

An Opus review (rev2) of version 8 found the gaps below. Each rule follows from that review, and none changes an owner decision.

- The wrapper that a process writes with follows the stored rotation state, and a write fence in the store enforces it (design decision 3).
- Each running instance stores the wrapper IDs that it holds, and start and finish refuse while one lacks a key (design decision 8).
- The start-up and restore cases are one table (design decision 10 and the spec requirement "Start-up with a rotation").
- A backup is refused while a rotation is active. This is the simplest rule. The other choice, a delete of the old blobs in a last step at finish, changes the order of the rewrap and leaves the live store with no point where a backup is safe (design decision 9).
- The old blob delete is a stored list, and finish needs the list empty (design decision 5).
- The service checks the action itself (design decision 11).

## What the review of version 17 changed (version 18)

- **Old key after the finish.** The store took a write under the old key after the finish, and an instance row was the only guard against a process that nobody sees. The fence now refuses each retired wrapper ID for ever, the registration compares the generation, and a batch is bound to its rotation and its claim (design decisions 2, 3 and 8). The scenario and the test that asked for the opposite are reversed.
- **One damaged record.** A check opens every record before the start (design decision 20), and an audited exclusion of named records opens the way for a record that no key opens (design decision 19).
- **Durable operations.** Each pass is a new operation, the first one is part of the start transaction, and a step loops over its batches (design decision 2).
- **Lock wait, reader race, label, orphan blob.** The wait is 5 seconds, below the timeouts of both databases. A reader follows a rewrap. The ciphertext, the ID and the generation come from one call. An orphan item key blob does hold an old wrap (design decisions 3 and 5).
- **Public SDK.** The parts of a rotation are internal packages (design decision 21).

## What the second review changed (version 19)

- **Item keys.** The false claim that no caller makes item keys is gone, and each step gives its cost.
- **A smaller exclusion (made smaller again after the third review, see below).** A mark on the record takes the place of a table with IDs, causes and an end route. One function gives the proof, and it needs a control blob. A storage error on a marked record fails the step (design decision 19).
- **Progress.** A step visits each record once, so a bad record cannot hold it. More than 1,000 findings need more than one round and no longer block for ever (design decisions 2 and 20).
- **Workers.** A worker without both keys gives the claim back (design decision 2).
- **The missing key.** The refusal at start for item keys and each way to accept a missing key are in the change `missing-key-encryption-keys`.

## What the third review changed

- **A mark never relaxes the key check.** The earlier text let a restore go on without the old key when only marked records named it. A backup is not authenticated (issue #5708), so a forged mark could hide a readable record. Now a restore needs the key of each record, marked or not. Only a key that the operator names, for item keys only, can be missing (the change `missing-key-encryption-keys`). A restore clears each mark, except the mark of an item key whose key blob is missing in the backup (design decision 19, rules 8 and 9).
- **A lost old key.** When each unmarked record has moved, a server with the new key alone starts and finishes the rotation (design decision 10, row 5a).
- **A backup with two old IDs.** The start warns about it, and the docs page gives the path through an empty installation (design decision 10).
- **ADR 151 is approved by the owner.** The missing key file of a marked item key was Q-5. The owner answered it narrowly on 31 December 2026, with the limits at the top of this proposal.
- **Text.** The answer for a marked record of each family, a damaged session key in use, the warning not to discard the old key after a restore, and the installation that cannot rotate are written down.

## Decisions of the lead (2026-12-21)

These are decisions of the lead and not of the owner.

- **The fresh step is always needed for start and finish.** The owner decision of 2026-11-20 is later than ADR 385 and names this case, and round 2 built the API path on it. Resume and show need the action only. The ADR of this change adds the case to the list in ADR 385 decision 5.
- **The exclude action.** Accepted with these conditions: it tells an unreadable record from a storage error, which is retried and never excluded; it works before the start and during a rotation; it names exact record IDs, never "all"; it needs a reason, the same action and the fresh step, and writes one audit entry for each record; it deletes nothing; the answer and the docs name the old key that must stay while older backups exist; finish shows the count; there is still no abort.
- **A restore with an excluded item key (owner, 2026-12-31; narrow).** A restore may go on with a missing or damaged blob of a marked item key only when the key blob is the lost key, after a preview of counts and a separate explicit selection of the exact item key ID in that restore, and only when the proof shows a proven historical event log, an obsolete plan or a job log. It never covers state, secrets, an active plan, installation or namespace data keys, unknown material or mixed uses; a key kind or content label alone is insufficient. Required retained evidence needs an independently readable copy or the exception stays blocked. The server audits the loss, marks unreadable items and prohibits replay. Loss is never authorized deletion. The mark stays, and the answer and one audit entry name the items.
- **A mark never relaxes the key check of a restore (lead, 2026-12-22).** There is no proof on a mark. The answer of the finish tells the operator that a backup with a damaged data key still needs the old key (design decision 19, rules 7 and 8).
- **The stricter restore check.** A restore needs the key of each record, and the refusal names each missing wrapper ID.

## Facts of main that changed this version (version 17)

The change was written at `74db479f9`. This version is checked against `6726d8f8b`. The differences are:

- **A fifth family.** Main has the session key ring (`session_keys`), which the text did not list. After the removal of the old key, the server would not start.
- **The state read inside a transaction.** The item key and the idempotency key are wrapped inside an open store transaction. A state read through the store in that place can wait for the transaction that waits for it. Design decision 3 now reads the state in the transaction of the caller for these two families.
- **A restore that runs.** The text refused a restore during a rotation, but not a rotation start during a restore. The swap of a restore could then bring rows of the old key in after the start.
- **The namespace fence.** A write of a data key and of an item key carries the fence of its namespace. The rewrap does too (design decision 2).
- **After a restore.** A restore empties the session key ring, and the server makes a new version with the key that it writes with. So a restored backup never holds the old wrapper ID alone, and a server with the old key alone does not start on it. The steps of design decision 10 stay as they were.
- **A finished rotation of another pair.** `Rotating` refused to wrap when the new key of the latest rotation was not one of its two keys, also after the finish. A later rotation to a third key could then block each write. Design decision 3 limits the refusal to a started rotation.
- **The fresh step.** ADR 385 made `Handler.fresh` opt-in. Start and finish use `Handler.freshAlways`, because the owner decision of 2026-11-20 asks for a fresh step with no condition.

## Security change

This change is security code: it handles key material, wrapping, start-up refusal and the audit record of a key change. It needs the Claude security review (rev2) on the exact head of its pull request before the pull request is queued. A new push needs a new verdict. Each layer has its own table of hostile cases in the design, and each guard has a test that fails when the guard is removed.

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Changed by" chain and the "Current rule" come from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)".

**ADR 23: Secrets and the built-in key-encryption key** (not owner-tagged; recorded as the reviewed recommendation of an agent session that the owner allowed to become the decision).

- Decisions that apply: 1 (extended by ADR 41), 3 (extended by ADR 151), 4 (changed by ADR 217).
- ADR 41 decision 12 also changes decision 3: the server needs a key at its start, also with no wrapped key in the database (now with ADR 238). ADR 151 decision 9 extends decision 3 to the item keys.
- Changed by: ADR 41, 45, 47, 151, 217, 237 (INDEX line for ADR 23). Current rule: this ADR, with ADR 41, 45, 47, 151, 217, 237.
- Quote 1: "The key comes from the environment variable `DUSTPAN_KEY_ENCRYPTION_KEY`, or from the file that `DUSTPAN_KEY_ENCRYPTION_KEY_FILE` names. The file must not be readable by group or others. The server never reads the key from a command-line flag, because flags show in process lists."
- Quote 3: "If the database holds wrapped keys, and the key is missing or does not match their wrapper ID, the server refuses to start. The error names the variable."
- Quote 4: "This ADR fixes the form now, so that a later rewrap command can rotate the key-encryption key with no format change. The rotation itself is a follow-up. Data keys never rotate, because their ciphertexts live in the stack config of the users."
- Effect: the old key source mirrors decision 1 (owner, 2026-11-20, question 2): a variable and a file, with the same file mode rule, and never a flag. "Data keys never rotate" means the data key values: the rewrap changes only their wrap. The "rewrap command" of decision 4 is the CLI group `opendustpan key-rotation` (owner, 2026-11-20, question 3). The refusal of decision 3 keeps its text and names the old key variable when a rotation is active.
- Conflict: none. A task records the rewrap command name in the new ADR.

**ADR 217: Customer-managed keys for each namespace: the key hierarchy and rotation (owner)** (all decisions owner-tagged).

- Decisions that apply: 19, 21 and 23 (current). Decisions 1 and 18 describe a hierarchy that main does not have.
- Changed by: ADR 220 changes decision 18; ADR 420 changes decision 1. Current rule: this ADR, with ADR 220, 420.
- Quote 19: "A rotation above them changes their wrap only."
- Quote 21: "The rewrap command of ADR 23 decision 4 wraps each namespace key version and each sign-in secret again. It does not touch customer keys. A restore of a backup made before a rotation of the key-encryption key needs the old key-encryption key, because the backup holds the wraps under it."
- Effect: main has no namespace key version, so the rewrap acts on the records that the key-encryption key wraps directly today. When the namespace key lands, the rewrap changes to its records in that change. Decision 21 is the reason that the rewrap never deletes old item key blobs in a backup target (owner, 2026-11-20, question 4). The restore rule holds as written.
- Quote 23: "**A restore of the installation** needs the key-encryption key. The check before apply (ADR 38 decision 3) opens each namespace key version."
- Effect of 21 and 23: a restore keeps its need for the key of each record that a key can open. A backup from before the finish needs the old key, and design decision 10 gives the steps. A backup from after the finish needs the new key. It can hold marked records under the old ID, and then it needs the old key too (design decision 19, rule 8).
- Conflict: none after the owner decision of 31 December 2026. This change has no restore that goes on without a key. The change `missing-key-encryption-keys` has the narrow owner-approved exception, with refusal as the default and the limits at the top of this proposal. ADR 453 records "Changes ADR 217 decisions 21 and 23 narrowly (owner, 2026-12-31)". The wording "namespace key version" in decision 21 is not met on main; this change records the difference and does not edit the ADR beyond the narrow entry.

**ADR 151: Redaction, and an item key for each history item** (approved by the owner: "The owner approved every decision of this ADR on 2026-10-17, after review rounds 1 and 2 of the pull request that adds it.").

- Decisions that apply: 2 (changed by ADR 217) and the consequence about rotation. The consequence is in the section "Consequences", not in a numbered decision; it extends decision 3 (extends ADR 23 decision 3).
- Changed by: ADR 154, 210, 217, 220, 384, 420. Current rule: this ADR, with ADR 154, 210, 217, 220, 384, 420.
- ADR 220 decision 7 also changes decision 2: the key blob is `namespaces/<namespace ID>/item-keys/<item key ID>/v<version>`, and ADR 281 adds the attempt part. The rewrap writes a new name of this form.
- Decision 9: "The wrapper IDs of the item key records count in the start-up check of ADR 23 decision 3, as the wrapper IDs of data keys do." Main does not follow it. This change counts an item key under a held ID and leaves the refusal for another ID to the change `missing-key-encryption-keys`. **Narrowly changed by the owner on 31 December 2026:** decision 9 gets a separate startup and restore exception with refusal as the default, an exact lost key ID in the startup configuration on each start, a preview of counts and a separate explicit selection per restore, and only proven historical event logs, obsolete plans and job logs. It never waives state, secrets, an active plan, installation or namespace data keys, unknown material or mixed uses; a key kind or content label alone is insufficient; required retained evidence needs an independently readable copy; the loss is audited, items are marked unreadable, replay is prohibited and loss is never authorized deletion. ADR 453 records "Changes ADR 151 decision 9 (owner, 2026-12-31)".
- Decision 22: "A key blob that is missing with no ledger object and no shredded record stays an error in a restore, as ADR 30 decision 8 says for a missing blob." The missing or damaged key blob of a marked item key is the narrow case of Q-5. **Changed by the owner on 31 December 2026, narrowly:** the error stays the default. A backup and its restore may go on only for a proven historical event log, an obsolete plan or a job log, after the preview of counts and the separate explicit selection of the exact item key ID in that restore, with the unreadable mark, audit, replay prohibition, retained-evidence copy rule and no authorized deletion. It never passes for state, secrets, an active plan, installation or namespace data keys, unknown material or mixed uses. ADR 453 records "Changes ADR 151 decision 22 (owner, 2026-12-31)" and ADR 151 the reverse item and its Changelog entry.
- Quote 1 (consequence): "A rotation of the key-encryption key (the rewrap command of ADR 23) must write a new key blob for each item key and delete the old one, in the live store and in each target. A target that holds a key wrapped by the old key-encryption key stays readable only with that key."
- Quote 2 (ADR 217 decision 21, owner): "A restore of a backup made before a rotation of the key-encryption key needs the old key-encryption key, because the backup holds the wraps under it."
- How the change obeys both: the rewrap writes a new blob for each item key and deletes the old blob in the live store, as the consequence says. It does not delete the old blob in a target, because a target belongs to backups, and a restore of an older backup needs the old blob with the old key (decision 21, owner). The second sentence of the consequence ("stays readable only with that key") already describes this state. Retention removes the old backups and so the old blobs (owner, 2026-11-20, question 4).
- Conflict: the words "and in each target" of the consequence contradict this. The owner decision of 2026-11-20 is later, names this case and wins. ADR 217 decision 21 (owner) agrees with it. The approval of 2026-10-17 covers the decisions of ADR 151, and these words are in its consequences. A task adds a "Changes:" item in a new ADR and the "Changed by" item in ADR 151, and the Changelog entry that ADR 365 asks for.

**ADR 238: `opendustpan serve` needs decisions** (not owner-tagged).

- Decisions that apply: 1 (current).
- Changed by: ADR 315 extends; ADR 356 changes decision 3; ADR 387 changes decisions 6 and 10. Current rule: this ADR, with ADR 315, 356, 387.
- Quote 1: "An explicit key. `serve` needs `DUSTPAN_KEY_ENCRYPTION_KEY`, `--key-encryption-key-file` (`DUSTPAN_KEY_ENCRYPTION_KEY_FILE`), or a KMS key-encryption key when that setting exists"
- Effect: the new key keeps its sources. The old key adds its own two sources and never a flag. No KMS setting exists, so none is added.
- Conflict: none.

**ADR 216: Namespace administration and the operator scope** (owner-tagged (owner) decisions).

- Decisions that apply: 3 and 4, the table and the list of operator actions; 5, the test of the table.
- Changed by: ADR 273 and ADR 393 change decision 8; ADR 407 extends decision 6. Current rule: this ADR, with ADR 273, 393, 407.
- Quote 5: "A test in `pkg/access` iterates each action constant of the area `installation:` (and of the old area `server:` while the code has it). It fails for each constant that the table of decision 3 or the list of decision 4 does not name. A new installation action cannot merge without a row."
- Quote 1: "On a self-hosted installation with the defaults of ADR 215 decision 19, one site administrator holds both scopes."
- Effect: the new action `installation:rotate-key-encryption-key` is an operator-scope action: it "changes how the whole installation runs" and "reads or writes data of more than one namespace" (decision 2). It needs a row in the table of decision 3 in the form of the existing rows (action, scope, namespace action, note): `installation:rotate-key-encryption-key` | operator | none | The key-encryption key wraps the data keys of every namespace. A task adds the row. The task changes no word of an owner decision. Main has no test of decision 5 (`rg 'ADR 216' --glob '*_test.go'` finds no hit); the row is the record.
- Conflict: none.

**ADR 210: The tool-neutral API prefix, paths, actions, versions and style** (not owner-tagged).

- Decision that applies: 7: "An action has two parts and one colon. The area is the object kind of the action, one word in lowercase letters". The name `installation:rotate-key-encryption-key` has the area `installation` and the verb phrase `rotate-key-encryption-key`.
- Changed by: ADR 247 extends decision 3; ADR 286 changes two words. Current rule: this ADR, with ADR 247, 286. Neither changes decision 7.
- Effect: the paths of the routes are under `/api/dustpan/v1`, as the store check routes are.
- Conflict: none.

**ADR 17: Every feature has a REST API, authorization and policy** (owner decision of 2026-10-10).

- Quote: "Each feature that OpenDustpan ships has a documented REST API. The console, the CLI and every other client use only that API." and "A test lists every route that the server registers and fails when a route has no declared action."
- Changed by: ADR 30, 222, 224 change; ADR 210, 266, 305, 326 extend. Current rule: this ADR, with ADR 30, 210, 222, 224, 266, 305, 326. ADR 222 and 224 replace the policy check on every change with gates at fixed decision points. None of these points is a key rotation, so this change adds no gate.
- Effect: the routes declare `installation:rotate-key-encryption-key` and `ServerObject`.
- Conflict: none.

**ADR 39: Commands never touch the database** (not owner-tagged).

- Quote 1: "`opendustpan serve` is the only command that opens the database, the blob store, a backup target or the key-encryption key. Every other command is a client of the REST API."
- Changed by: ADR 237, 238, 245 change decisions 1 and 4. Current rule: this ADR, with ADR 237, 238, 245.
- Effect: `opendustpan key-rotation` never reads a key. It sends a request with `--server` and a token, and prints the answer. Only `serve` reads the old key.

**ADR 364: Unexported fields and golangci-lint before added checks (owner, 2026-11-10)** (owner-tagged).
- Decisions that apply: 1.
- Quote: "The guard against a bug class is Go visibility first. Fields are unexported, so that only a constructor can make a value, and the constructor checks the invariants of the value. Rules that visibility cannot express go into the existing golangci-lint configuration (for example `forbidigo`, `depguard` and `exhaustruct`). This decision adds no custom analyzer and no new tool."
- Effect: the guard against a plain `Unwrap` of a cursor is visibility (the port `secret.CursorSealer`, which has no `Unwrap`) and one `forbidigo` rule for the remaining callers. The change adds no source-scan test, no analyzer and no tool (round 4).
- Conflict: none.

**ADR 281: Any S3-compatible store: the database decides which write wins** (not owner-tagged).

- Applies: item 8 of the work list: "A rewrap writes a key that holds an attempt part, and the record names that key." and "The reaper does not delete a new item key blob before its row commits."
- Changed by: ADR 340 changes decision 2. Current rule: this ADR, with ADR 340.
- Effect: design decision 5 writes the new blob with a new attempt part and names it in the record.
- Conflict: none.

**ADR 297: Console sessions are sealed cookies, not stored sessions** (not owner-tagged).

- Decisions that apply: 10 (changed by ADR 420) and 11.
- Changed by: ADR 301 extends decision 1; ADR 333 extends decision 4; ADR 420 changes decision 10. Current rule: this ADR, with ADR 301, 333, 420.
- Quote 10: "The key-encryption key wraps each version (ADR 217), and SQL keeps the wrapped version (`session.KeyStore`)." and "A version that does not unwrap stops the start of the server."
- Effect: the session key versions are the fifth family. A rewrap keeps the ID, the times and the key value of each version, so each session stays valid. After a leak of the key-encryption key, an attacker with a copy of the database knows the session keys too. The docs page tells the operator to rotate the ring with `retireAll` after the finish.
- Conflict: none.

**ADR 385: A fresh step is opt-in** (decision 1 is owner-tagged, 2026-11-15).

- Changed by: ADR 431 changes decision 2. Current rule: this ADR, with ADR 431.
- Quote 1: "It covers only the normal dangerous actions that use 2FA step-up (owner, 2026-11-15)."
- Effect: the owner decision on this change is of 2026-11-20 and gives the fresh step no condition. So start and finish use the guard that reads no setting, as the local-user reset does.
- Decision 5 lists the steps that do not depend on the setting. The lead decided on 2026-12-21 that start and finish of a rotation join that list, and an exclusion with them. The ADR of this change extends decision 5, with the reverse item in ADR 385.
- Conflict: none. The later owner decision of 2026-11-20 names this case.

**ADR 227: One fresh-authentication window** (decisions 2 and 3 are owner-tagged).

- Decisions that apply: 2 and 6. Changed by: ADR 385 changes decision 3 and extends decision 2; ADR 301, 320, 339, 354, 373 and 390 extend. Current rule: this ADR, with ADR 301, 320, 339, 354, 373, 385, 390.
- Quote 6: "An access token never gives a fresh authentication."
- Effect: the step uses the one window `freshAuthSeconds`. An agent never has a fresh authentication (ADR 354), so an agent cannot start or finish a rotation.
- Conflict: none.

**ADR 30: Backups and restore** (not owner-tagged; the owner allowed the recommendation of an agent to become the decision, and says that a new ADR can supersede it).

- Decisions that apply: 7 and 8. Changed by: ADR 41 changes decision 7 (sealed OpenTofu state); ADR 35, 38, 39, 42, 151, 210, 218, 248 and 281 change or extend other decisions. Current rule: this ADR, with ADR 35, 38, 39, 41, 42, 151, 210, 218, 248, 281.
- Quote 7: "If the manifest lists wrapper IDs, restore stops before it writes anything, unless the key gives one of them and opens one data key."
- Effect: this change needs the key of each ID of the manifest. With one key of two, the restore on main ends with records that no key of the server opens. The new rule is stricter: it refuses a restore that main allows, and it allows none that main refuses.
- Conflict: yes, with a decision that is not owner-tagged. The ADR of this change says "Changes ADR 30 decision 7", in the pull request of task 0.4.
- Decision 8 lists the steps of a restore, with the check of the blobs. ADR 151 decision 22 changed it for shredded and purged blobs. The narrow owner-approved case of 31 December 2026 adds the missing or damaged key blob of a marked item key, with all limits of that decision. ADR 453 records "Changes ADR 30 decision 8 (owner, 2026-12-31)".

**ADR 38: Restore through the server, in maintenance mode** (not owner-tagged; its context says that the owner decided that the server does the restore).

- Decision that applies: 3. Changed by: ADR 42, 48, 70, 151, 210, 212 and 248. Current rule: this ADR, with these.
- Quote 3: "The server checks the backup before it changes any live data", with "the key-encryption key (ADR 30 decision 7)" and "every blob that the manifest names: present, with the size and checksum from the manifest".
- Effect: each new check of this change runs in that place, before maintenance mode. A marked item key with no blob is no blob of the manifest: the manifest names it in a list of its own. The clear of a mark happens in the staging area and not in the live data.
- Conflict: none.

**ADR 420: Purpose keys: a key for one purpose can come from a key version** (owner-tagged decisions).

- Decisions that apply: 1 and 2. Extended by ADR 426 (decision 4). Current rule: this ADR, with ADR 426.
- Quote 1: "A **key version** is a key that the server stores, wraps, rotates, retires, destroys or shreds, or that a backup or a person can hold."
- Effect: each session key version is a key version that the key-encryption key wraps. The rewrap derives no key and changes no key value.
- Conflict: none.

## Open questions

Open questions: none. The owner answered the last question (Q-5) on 31
December 2026 with the decision at the top of this proposal. The earlier
question Q-4 is gone: a mark never relaxes the key check (lead, 2026-12-22).

### Answered questions

**Q-5 (answered by the owner, narrow yes, 2026-12-31).** Question: may a
backup and its restore go on when the small key file of an old event log,
plan or job log is missing or damaged, if an administrator marked that item
as unreadable before? Answer: yes, narrowly, under every limit of the owner
decision of 31 December 2026:

- Only proven historical event logs, obsolete plans and job logs qualify. A
  key kind or content label alone is insufficient.
- The server never waives a key that protects state, secrets, an active
  plan, installation or namespace data keys, unknown material or mixed
  uses.
- Required retained evidence needs an independently readable copy, or the
  exception remains blocked.
- The loss is audited, the items are marked unreadable and replay is
  prohibited. Loss is never authorized deletion.
- A restore needs a preview of the counts and a separate explicit selection
  of the exact item key ID in that restore. The manifest naming the item key
  alone is not a selection.

The backup rule is design decision 19, rule 10 of `design.md`; the missing
key startup and restore rules and the proof are in the proposal and design of
`missing-key-encryption-keys`.

**Q-3 (answered by the owner, option (a)).** Question: what is the API path
for a site administrator when the MFA policy asks for a second factor?
Answer: under a second-factor rule, start and finish of a rotation need a
console session from a passkey sign-in in a browser. The page documents no
`curl` path for that case.

Facts on main (re-read at `74db479f9`):
- "A password sign-in next to an identity provider needs a second factor. The server cannot ask for a second factor yet. So when you set the switch to `"true"` on an installation with an identity provider, each password sign-in answers `403` with the error code `local-user.second-factor-required`." (`docs/guides/local-users.md:51-54`).
- "The server does not ask for a passkey as a second factor yet." (`docs/guides/passkeys.md:11-12`). A passkey is a sign-in of its own for a local user (`pkg/mfa/mfa.go:5`).
- The fresh code is `requireFresh` (`internal/api/server/freshness.go:153-175`): a request with no console session, such as an access token, returns `errFreshStepRequired` (403 `mfa.fresh-step-required`). `Handler.fresh` passes a session only when the check of `sessionauth.Fresh` with the auth time of the session and the window holds (`internal/api/server/freshness.go:288`).
- The password sign-in sets the auth time of the session (`internal/localusersvc/signin.go:203`) and the passkey sign-in sets it too (`internal/api/server/passkeysignin.go:348`). The step-up port is not a sign-in: "No adapter and no service implements them yet" (`internal/stepup/stepup.go:1-7`).
- The owner-tagged freshness decision is ADR 227 (decision 2 "One window everywhere (owner)"); ADR 56 is not owner-tagged, and ADR 227 supersedes its decisions 2 and 3.
- Decision 12 of round 4 said a TOTP second step works from `curl`. That fact was wrong. Decision 12 is withdrawn in the record as "wrong fact, returned to the owner" and is not deleted from the history of this change. The owner answer to Q-3 replaces its text.

Effect: the docs page says that under a second-factor rule the site
administrator signs in with a passkey in a browser console session, and
gives no `curl` path. The tasks that Q-3 blocked are open again (task 4.4).
The first documented path (password sign-in, for an installation with no
second-factor rule) stays as written.

All other questions are answered by the owner on 2026-11-20 (section "Owner
decisions"):

| Question | Answer (owner, 2026-11-20) | Where it lands |
| --- | --- | --- |
| 1. Which action, which holder, fresh step | New installation action, site administrator only, fresh step | Spec requirement "Authorize a rotation"; tasks 4.1 and 3.3 |
| 2. Source of the old key | `DUSTPAN_KEY_ENCRYPTION_KEY_OLD` and `_OLD_FILE`, mirror of ADR 23 decision 1 | Spec requirement "Stage the old key"; task 4.3 |
| 3. API, command or both | A REST API and a CLI command that is a client of it | Spec requirement "Rotation API and command"; tasks 4.2 and 4.4 |
| 4. Old item key blobs in targets | Not deleted; retention removes old backups | Spec requirement "Keep blobs in targets"; task 4.5 |
| R2-1. How a person reaches start and finish before the console exists | The documented API path with a password sign-in; the CLI prints it | Spec requirement "Rotation API and command"; task 4.4 |
| R2-2. What abort means | There is no abort; a rotation only moves forward | Spec requirement "Finish"; design decision 13 |
| R2-3. A process that holds the old key after finish | The server refuses to start and names the variable | Spec requirement "Start-up with a rotation"; design decision 10 |
| 12 (was Q-1). The API path under an MFA policy | Withdrawn: wrong fact, returned to the owner. Main has no second sign-in step (`docs/guides/local-users.md:51-54`) | Replaced by Q-3 |
| Q-3. The API path under a second-factor rule | Option (a): start and finish need a console session from a passkey sign-in in a browser; the page documents no `curl` path for that case | Spec scenario "Second-factor rule"; design decision 14; task 4.4 |
| Q-5. A missing or damaged key blob of a marked item key | Narrow yes (owner, 2026-12-31) under all limits of the owner decision at the top of this proposal | Spec requirement "Exclude an unreadable record" and "Restore across a rotation"; design decision 19, rule 10; tasks 6.6a and 6.10 |
| 13 (was B-c). A restore of a backup from before the rotation | Row 11 refuses only when the stored data holds no old ID; the restored backup runs on a `Rotating` (B, A) server through `POST /api/dustpan/v1/restores`, then a `Rotating` (A, B) server starts (row 12) and runs a new rotation; this keeps ADR 217 decision 21 | Spec requirement "Start-up with a rotation" (rows 11 and 12, scenario "Restore of a backup from before the rotation"); design decision 10; task 1.9 |

Design choices that follow from the answers and that the PM can check (they
need no new owner decision): the fresh step applies to start and finish
only, and the commands `start` and `finish` send no request, as the audit
chain approval does, because an access token never gives a fresh step.
