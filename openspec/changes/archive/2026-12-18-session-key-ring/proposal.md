---
version: 7
---

Issue: #3257.

## Why

Personas:

- An operator or a site administrator who runs an installation with more than one instance (issue 3257).
- A developer whose destroy approval needs a fresh step (issue 3257).
- A later change that signs a short-lived download URL: the change `pulumi-plugin-signed-url` (draft pull request #5098).

The server must seal the cookies of a console session (ADR 297 decisions 9 to 11). On main only the ports exist: `session.Sealer`, `session.StateSealer` and `session.KeyStore` (`pkg/session/cookie.go:378`, `:400` and `:444`). No code implements them, no SQL table holds a session key version, and each case of their conformance suites skips (`pkg/session/sessiontest/cookie.go:21` `skipCases`). So no cookie can be sealed, and the fresh step of a person has no place to live (issue 3257, question 2: a sealed cookie).

The owner decided on 2026-12-16 that the signed download URL of a Pulumi plugin (`pulumi-plugin-signed-url`) uses a key that the server derives from this ring, and ADR 420 records the decision: HKDF-SHA-256 from the version that seals now, with the fixed purpose label `opendustpan plugin-download-url v1`. The token names the key ID. The verifier accepts each version that is not retired. Another use, for example `signed-file-urls-registry-need`, needs its own row in the catalog of ADR 420 decision 4, with a new ADR, before it gets a label. So this change also makes the purpose-key derivation API, and makes sure that a sealed session value never verifies as a URL token, and that a URL token never opens as a sealed session value.

This change makes the key ring, the sealers and the purpose keys. It does not move the console sessions to sealed cookies: the change `session-fresh-cookie` does that, and its task 0.0 waits for this change. ADR 297 does not require both in one change: decision 10 and decision 11 describe the ring alone, and no decision of ADR 297 says that the ring and the cookies land together.

The path after this change:

1. The server starts and finds no ring. It makes the first version, which seals at once, and writes `session:key-added` with the cause `first-start`.
   - Error: a stored version does not unwrap. The server does not start. The log line names the key ID and the wrapper ID, never the key: `session key sk-… does not unwrap with key-encryption key <wrapper ID>: start the server with the key-encryption key that wrapped it`. The docs page `docs/guides/session-keys.md` has the steps. No command repairs it: the operator gives the right key, or runs a restore, which makes a new ring.
2. An administrator reads the ring with `GET /api/dustpan/v1/session-keys`: the key IDs, the times and the state of each version, the effective rotation values and the purpose labels. The answer never holds a key.
   - Error: `403` with the opaque body `forbidden` and the code `access.denied` when the token does not hold `server:manage-sign-in`, as for each installation route. The audit entry of the denial names the action. `GET /api/dustpan/v1/me/grants` shows which grants the caller holds.
3. The server rotates each `session.keyRotationDays` days (default 30, from 1 to 30) and when a replica reaches the seal count. A new version seals 5 minutes after its creation. The server retires a superseded version after the longest maximum length of a session plus one reload interval. Each change writes an audit entry.
   - The operator sets a shorter period with `PATCH /api/dustpan/v1/settings` and `{"session.keyRotationDays": 7}`. A value outside 1 to 30 answers `400` with the code `settings.value-invalid` and the message `session.keyRotationDays must be a whole number from 1 to 30`. `GET /api/dustpan/v1/settings` shows the effective value and its layer.
4. An administrator ends each session and each signed URL at once with `POST /api/dustpan/v1/session-keys/rotate` and `{"retireAll": true, "reason": "…"}`.
   - Error: `400` with the NEW code `session.reason-required` and the message `the rotation needs a reason of 1 to 500 characters` when the reason is empty or too long. Error: `403` with the code `mfa.fresh-step-required` from `freshstep.Guard` when the fresh-step policy requires a fresh step; the console then asks for the step, as for each other write that needs it.
5. A later change signs a URL: it asks the ring for the signing key of its purpose, puts the key ID in the token, and verifies with the key of the key ID in the token.
   - Error: a token with a retired or unknown key ID gives `session.ErrPurposeKeyUnknown`. The consumer answers with its own error code, for example `registry.signature-invalid`.
6. After a restore of the database outside the backup feature (a snapshot or a restore to a point in time), the docs page `docs/guides/session-keys.md` tells the operator to run `retireAll` (ADR 297 decision 11).

Depends on:

- `fresh-auth-enabled-setting`, for `pkg/freshstep` (task 0.0) and `freshstep.Guard` (task 2.6). `pkg/freshstep` is on main: `test -d pkg/freshstep` exits 0 (16 Dec 2026).

## Evidence

Each command ran on main at 7da9559 on 16 Dec 2026.

- No implementation of the ports:
  ```
  $ rg -n 'SealAccess\(|OpenAccess\(' --glob '*.go'
  pkg/session/cookie.go:381:	SealAccess(ctx context.Context, c AccessClaims) (string, error)
  pkg/session/cookie.go:383:	OpenAccess(ctx context.Context, raw string, now time.Time) (AccessClaims, error)
  ```
- No table:
  ```
  $ rg -n session_keys internal/store --glob '*.sql'
  (no output, exit 1)
  ```
- No purpose-key API:
  ```
  $ rg -n -i 'PurposeKey|purpose key' --glob '*.go'
  (no output, exit 1)
  ```
- Each conformance case of the three ports skips with one helper:
  ```
  $ rg -c 't.Skip\(designOnly\)' pkg/session/sessiontest/cookie.go
  1
  ```
  The helper `skipCases` (`pkg/session/sessiontest/cookie.go:21`) skips each name of `RunSealer` (`:34`), `RunStateSealer` (`:92`) and `RunKeyStore` (`:153`). `pkg/session/sessiontest/cookie_test.go:16`, `:20` and `:24` call them with a nil factory.
- The project already uses HKDF from the Go standard library, so the derivation adds no dependency:
  ```
  $ rg -n 'crypto/hkdf|hkdf\.' --glob '*.go'
  pkg/secret/stream.go:7:	"crypto/hkdf"
  pkg/secret/stream.go:134:	key, err := hkdf.Key(sha256.New, dek, salt, streamKeyInfo, dataKeyBytes)
  ```
- `secret.Wrapper` (`pkg/secret/secret.go:128`) wraps a key with the key-encryption key and binds it to associated data.
- The action of the sign-in settings is `server:manage-sign-in` (`pkg/identity/identity.go:457` `ActionServerManageSignIn`). ADR 297 decision 11 writes `installation:manage-sign-in`; the code name is `server:manage-sign-in`, and this change uses the code name.

## Fix boundary

- A table `session_keys` in the baseline of each dialect (`internal/store/sqlite/migrations/0168_baseline.sql`, `internal/store/postgres/migrations/0168_baseline.sql`), and the adapters of `session.KeyStore` that run the filled conformance suite.
- The implementation of `session.Sealer` and `session.StateSealer`: AES-256-GCM with the associated data of ADR 297 decision 9, the in-memory ring, the reload and the seal count. Their conformance suites, filled.
- The purpose-key derivation: the NEW port `sessionkeysvc.PurposeKeys`, the NEW types `sessionkeysvc.Purpose` and `sessionkeysvc.PurposeKey`, one purpose label (`opendustpan plugin-download-url v1`, the catalog of ADR 420 decision 4), and the NEW conformance suite `sessionkeytest.RunPurposeKeys`.
- The rotation (decision 11): each `session.keyRotationDays` days, at the seal count, the retirement of a superseded version, and `retireAll`. The audit entries `session:key-added`, `session:key-retired` and `session:keys-rotated` (ADR 297 decision 21).
- The NEW routes `GET /api/dustpan/v1/session-keys` and `POST /api/dustpan/v1/session-keys/rotate` of the installation API, with the effective rotation values in the read.

Not in this change:

- The cookies of a console session and the routes that issue them (`session-fresh-cookie`).
- The format of a URL token, its routes, its checks and the audit entry of each refused verify (`pulumi-plugin-signed-url`). That change uses `sessionkeysvc.PurposeKeys`. ADR 420 decision 3.6 requires that its token prefix differs from the prefix `v1.` of a sealed session value.

## Files

- `pkg/session/cookie.go` (the NEW errors and the NEW key ID check only; the ports do not change), `internal/sessionkeysvc/sealer.go` (NEW), `internal/sessionkeysvc/keyring.go` (NEW), `internal/sessionkeysvc/purpose.go` (NEW) and their tests `internal/sessionkeysvc/sealer_test.go`, `internal/sessionkeysvc/keyring_test.go`, `internal/sessionkeysvc/purpose_test.go` (NEW)
- `pkg/session/sessiontest/cookie.go`, `pkg/session/sessiontest/cookie_test.go`, `internal/sessionkeysvc/sessionkeytest/purpose.go` (NEW), `internal/sessionkeysvc/sessionkeytest/memkeystore.go` (NEW, the `MemKeyStore` test fake)
- `internal/sessionkeysvc/export_test.go` (NEW, a purpose of the tests only), `pkg/session/keyrotation_setting_test.go` (NEW), `.golangci.yml` (the `depguard` rule for `crypto/hkdf`), `internal/errcode/catalog_session.go` (the NEW code `session.reason-required`)
- `internal/store/sqlite/migrations/0168_baseline.sql`, `internal/store/postgres/migrations/0168_baseline.sql`, `internal/store/sqlite/queries.sql`, `internal/store/postgres/queries.sql`, `internal/db` (generated)
- `internal/store/sqlite/sessionkeys.go` (NEW), `internal/store/postgres/sessionkeys.go` (NEW), `internal/store/sqlite/session_keys_test.go` (NEW), `internal/store/postgres/session_keys_test.go` (NEW)
- `pkg/backup/coverage.go`, `internal/store/sqlite/backup_columns.go`, `internal/store/postgres/backup.go`, `pkg/store/storetest/backup_test.go`
- `internal/api/server/sessionkeys.go` (NEW), `internal/api/server/sessionkeys_test.go` (NEW), `internal/api/server/server.go`, `internal/api/server/operations.go`, and the keyed `Config{` literals of task 2.7
- `pkg/session/keyrotation_setting.go` (NEW, the declaration of `session.keyRotationDays`), `pkg/dustpan` (wiring), `internal/api/apidesc/openapi.json` (generated), `docs/guides/session-keys.md` (NEW), `e2e/e2e_test.go`

## Check

- `go test ./pkg/session/... -count=1` and `go test ./internal/store/sqlite ./internal/store/postgres -run TestSessionKeyConformance -timeout 60m -count=1`
- `go test ./internal/api/server -run TestSessionKeysRoute -count=1`
- `make e2e` with a start of two servers on one database

## What main already does

- `session.Sealer` is the port that seals and opens the access, the refresh and the Git host token cookie, and has no implementation (`pkg/session/cookie.go:378 (type Sealer)`).
- `session.StateSealer` is the port for the state of a sign-in and the nonces, and has no implementation (`pkg/session/cookie.go:400 (type StateSealer)`).
- `session.KeyStore` is the persistence port of the ring. A backup never holds a key version (`pkg/session/cookie.go:444 (type KeyStore)`).
- `session.KeyIDPrefix` is `sk-` (`pkg/session/cookie.go:114`), `session.KeySealDelay` is 5 minutes and `session.KeySealCountRotate` is 2^27 (`pkg/session/cookie.go:100` to `:107`).
- The conformance suites of the three ports are lists of case names that skip (`pkg/session/sessiontest/cookie.go:34`, `:92`, `:153`).
- `ident.NewID` makes a prefix and 20 random lowercase letters and digits (`internal/ident/ident.go:100`).
- `secret.Wrapper` wraps and unwraps a key with its ID (`pkg/secret/secret.go:128 (type Wrapper)`).

## ADR check

- **ADR 297** (owner direction of 31 October 2026, so owner-tagged; "Changed by": ADR 301 extends decision 1, ADR 333 extends decision 4; neither touches decisions 9 to 11 or 21; ADR 420 changes decision 10; Current rule: "this ADR, with ADR 301, 333", and ADR 420 when its pull request #5100 merges).
  - Decision 9: "The seal is AES-256-GCM from the Go standard library, with a random 96-bit nonce. The associated data holds the format version, the name of the cookie (or `dpop-nonce`) and the key ID". "When its count passes 2^27, it adds a new version at once". This change implements it.
  - Decision 10: "A session key version is a random 256-bit key, with an ID with the prefix `sk-`. The key-encryption key wraps each version (ADR 217) … No key comes from another key, as ADR 217 says. Only the sealer opens a version, and its keys never leave the memory of the process." ADR 420 decision 5 changes this decision: "The ring gives a purpose key through a port (`sessionkeysvc.PurposeKeys`) … It never returns the raw bytes of a version." and "only the ring code reads the raw bytes of a version". This change follows ADR 420. The versions stay random (ADR 420 decision 2).
  - Decision 11: "The period is a setting (`session.keyRotationDays`), and the API shows its effective value." "Each change writes an audit entry." "A backup holds no session key version, and a restore makes a new ring." This change implements it.
  - Decision 21: "`session:key-added`, `session:key-retired`, `session:keys-rotated`." This change writes these three.
- **ADR 217** (owner-tagged: the title carries "(owner)"; "Changed by": ADR 220 changes decision 18 only; Current rule: "this ADR, with ADR 220"). Decision 1: "A namespace key version is a random 256-bit key. The server never derives one key from another key." ADR 420 changes decision 1: "'The server never derives one key from another key' now applies to key versions. A purpose key under this ADR can come from a key version." No conflict remains. `pkg/secret/stream.go:134` (read only) is the other purpose key of the catalog; this change does not change it.
- **ADR 250** (no owner tag; "Changed by": ADR 382 extends decision 3, ADR 396 extends decision 5). The five steps for each input: the design gives one layer table and one hostile test for each step and each layer (design, "Defense in depth").
- **ADR 364**: no custom analyzer and no new tool. The design uses unexported fields and constructors.
- **ADR 362**: a stored reference uses the stable ID. A token names the key ID, which never changes and is never reused.
- **ADR 420** (owner-tagged: each decision carries "(owner)"; accepted 2026-12-16 in pull request #5100; changed by nothing). The decisions that apply:
  - Decision 3.2: "The HKDF info is one purpose label. The label is a constant in code, from a closed set, and it ends with a version (`v1`)." The design uses the label as the whole info, with no salt.
  - Decision 3.4: "The server never writes a purpose key to SQL, a blob, a backup, a file, a log, an audit entry, an error, a metric or an API answer." Task 1.3b tests it.
  - Decision 3.5: "The purpose key goes to its user in an unexported type that gives an operation (a MAC, an AEAD), not the bytes". `sessionkeysvc.PurposeKey` gives `MAC` and `Verify` only.
  - Decision 3.6: "The MAC input or the associated data holds the purpose label." The MAC input holds the label and the key ID.
  - Decision 4: the catalog row "`opendustpan plugin-download-url v1` | the session key version that seals now (verify: any version that is not retired) | none | HMAC-SHA-256". This change declares this label only.
  - Decision 5: "A retire of each version (`retireAll`) ends each value of each purpose within one reload interval" and "a restore ends each value of each purpose of the ring". "A MAC with a purpose key uses no nonce and does not count."
  - Decision 6: the hostile tests (another purpose, the parent itself, a retired parent, an unknown label, a label from input, an unknown parent ID, no exported raw bytes). Task 1.4 names each.
  - Decision 7: "The security model page lists the purpose keys, their parents and what ends them. The glossary has the term 'Purpose key'." The pull request of ADR 420 adds both. This change does not edit them (task 2.11).
- **ADR 15**: the owner made the decision, and ADR 420 records it, so no RFC is needed.

ADR 420 resolves the two earlier conflicts with ADR 297 decision 10 and ADR 217 decision 1. This change writes no ADR. Task 0.2 makes the purpose-key tasks wait until ADR 420 is on main.

## Open questions

Open questions: none.

Considered and answered:

- Is a session key a secret in a backup? No. ADR 297 decision 11: a backup holds no version and a restore makes a new ring.
- Does this change issue a cookie? No. `session-fresh-cookie` does.
- Must the ring and the move of the console sessions land together? No. ADR 297 decisions 10 and 11 describe the ring alone (quoted above).
- Can a purpose key come from a session key version, against ADR 297 decision 10 and ADR 217 decision 1? Yes. ADR 420 (owner, 2026-12-16) changes both decisions (quoted above).
- Which version gives the signing key of a purpose? The version that seals now (ADR 420 decision 4).
- Which versions give a verifying key? Each version that is not retired, also a version that does not seal yet (ADR 420 decision 4). A version before its `SealsFrom` opens and verifies, as for cookies (ADR 297 decision 11).
- Does `retireAll` end the signed URLs? Yes. It retires each earlier version, so each token that names one fails at once. The docs page says so.
- Does a derived key use up the seal budget of decision 9? No. A purpose key is an HMAC key, with no nonce. Only a seal adds to the count.
- Can a new use pick its own label? No. The labels are a closed set in `pkg/session`, and each label is a row of the catalog of ADR 420 decision 4. A new use needs a new ADR first.
- Does `signed-file-urls-registry-need` get a label here? No. The catalog of ADR 420 has no row for it. Follow-up: a new ADR row for its label, then its own change.
- Can a consumer check that a rotation never ends its values early? Yes. `PurposeKeys.SealToRetire` gives the gap (design decision 5a), and the signer of `pulumi-plugin-signed-url` refuses to start when its 360 seconds are not shorter (lead, 2026-12-16).
- Does `retireAll` end each signed URL on purpose? Yes (ADR 420 decision 5; lead, 2026-12-16).
- What does a running server do after an online restore empties `session_keys`? It drops each version that the store does not list at the next reload, and adds a version that seals at once with the cause `restore` (design decision 8a; ADR 420 decisions 3.3 and 5: a restore ends each value of each purpose).
- What does a replica do when it cannot read the store? After 5 minutes with no successful reload it refuses each seal, open and purpose key with `ErrRingStale` (design decision 8b), so it never keeps a retired or restored-away version alive.
- What happens with no key-encryption key? The server does not start: `opendustpan serve` refuses (`cmd/opendustpan/main.go:930`), `dustpan.NewServer` refuses (`pkg/dustpan/dustpan.go:1967`), and `NewRing` refuses a nil wrapper (design, "No key-encryption key"). No state with no ring exists.
- Which action guards the routes? `server:manage-sign-in`, the code name of the action of ADR 297 decision 11 (evidence above).
- What is the range of `session.keyRotationDays`? 1 to 30. The budget of ADR 297 decision 9 is computed for 30 days, and the ADR says that a larger installation sets a shorter period, never a longer one.

The adversarial second pass (project rule 6) by a model of another provider has not run. The author's own pass added: a token that a consumer builds in the cookie form `v1.<key ID>.<base64url>`, a MAC of one purpose given to another purpose (with a purpose of the tests only), a zero `Purpose` value, a label equal to a cookie name, a verify during the on-demand reload limit, a signing key asked for before the first version seals, and a key ID with the right prefix and the wrong length. Each one is a scenario and a test below.
