---
version: 7
---

Issue: #3257.

## Why

Personas:

- An operator or a site administrator who runs an installation with more than one instance (issue 3257).
- A developer whose destroy approval needs a fresh step (issue 3257).
- An embedder or a later change that signs a short-lived download URL: the changes `pulumi-plugin-signed-url` (draft pull request #5098) and `signed-file-urls-registry-need`.

The server must seal the cookies of a console session (ADR 297 decisions 9 to 11). On main only the ports exist: `session.Sealer`, `session.StateSealer` and `session.KeyStore` (`pkg/session/cookie.go:378`, `:400` and `:444`). No code implements them, no SQL table holds a session key version, and each case of their conformance suites skips (`pkg/session/sessiontest/cookie.go:21` `skipCases`). So no cookie can be sealed, and the fresh step of a person has no place to live (issue 3257, question 2: a sealed cookie).

The owner decided on 2026-12-16 that the signed download URLs of `pulumi-plugin-signed-url` and `signed-file-urls-registry-need` use a key that the server derives from this ring: HKDF-SHA256 from the version that seals now, with a fixed purpose label for each use. The token names the key ID. The verifier accepts each version that is not retired. So this change also makes the purpose-key derivation API, and makes sure that a sealed session value never verifies as a URL token, and that a URL token never opens as a sealed session value.

This change makes the key ring, the sealers and the purpose keys. It does not move the console sessions to sealed cookies: the change `session-fresh-cookie` does that, and its task 0.0 waits for this change. ADR 297 does not require both in one change: decision 10 and decision 11 describe the ring alone, and no decision of ADR 297 says that the ring and the cookies land together.

The path after this change:

1. The server starts and finds no ring. It makes the first version, which seals at once, and writes `session:key-added` with the cause `first-start`.
   - Error: a stored version does not unwrap. The server does not start. The log line names the key ID and the wrapper ID, never the key: `session key sk-… does not unwrap with key-encryption key <wrapper ID>: start the server with the key-encryption key that wrapped it`. The docs page `docs/guides/session-keys.md` has the steps. No command repairs it: the operator gives the right key, or runs a restore, which makes a new ring.
2. An administrator reads the ring with `GET /api/server/session-keys`: the key IDs, the times and the state of each version, the effective rotation values and the purpose labels. The answer never holds a key.
   - Error: `403` with the opaque body `forbidden` and the code `access.denied` when the token does not hold `server:manage-sign-in`, as for each installation route. The audit entry of the denial names the action. `GET /api/dustpan/v1/me/grants` shows which grants the caller holds.
3. The server rotates each `session.keyRotationDays` days (default 30, from 1 to 30) and when a replica reaches the seal count. A new version seals 5 minutes after its creation. The server retires a superseded version after the longest maximum length of a session plus one reload interval. Each change writes an audit entry.
   - The operator sets a shorter period with `PATCH /api/dustpan/v1/settings` and `{"session.keyRotationDays": 7}`. A value outside 1 to 30 answers `400` with the code `settings.value-invalid` and the message `session.keyRotationDays must be a whole number from 1 to 30`. `GET /api/dustpan/v1/settings` shows the effective value and its layer.
4. An administrator ends each session and each signed URL at once with `POST /api/server/session-keys/rotate` and `{"retireAll": true, "reason": "…"}`.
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
- The purpose-key derivation: the NEW port `session.PurposeKeys`, the NEW types `session.Purpose` and `session.PurposeKey`, two purpose labels (`registry-plugin-url`, `registry-file-url`), and the NEW conformance suite `sessiontest.RunPurposeKeys`.
- The rotation (decision 11): each `session.keyRotationDays` days, at the seal count, the retirement of a superseded version, and `retireAll`. The audit entries `session:key-added`, `session:key-retired` and `session:keys-rotated` (ADR 297 decision 21).
- The NEW routes `GET /api/server/session-keys` and `POST /api/server/session-keys/rotate` of the installation API, with the effective rotation values in the read.

Not in this change:

- The cookies of a console session and the routes that issue them (`session-fresh-cookie`).
- The format of a URL token, its routes and its checks (`pulumi-plugin-signed-url`, `signed-file-urls-registry-need`). Those changes use `session.PurposeKeys`.

## Files

- `pkg/session/cookie.go` (the NEW errors and the NEW key ID check only; the ports do not change), `pkg/session/sealer.go` (NEW), `pkg/session/keyring.go` (NEW), `pkg/session/purpose.go` (NEW) and their tests `pkg/session/sealer_test.go`, `pkg/session/keyring_test.go`, `pkg/session/purpose_test.go` (NEW)
- `pkg/session/sessiontest/cookie.go`, `pkg/session/sessiontest/cookie_test.go`, `pkg/session/sessiontest/purpose.go` (NEW), `pkg/session/sessiontest/memkeystore.go` (NEW, the `MemKeyStore` test fake)
- `pkg/session/keyrotation_setting_test.go` (NEW), `.golangci.yml` (the `depguard` rule for `crypto/hkdf`), `internal/errcode/catalog_session.go` (the NEW code `session.reason-required`)
- `internal/store/sqlite/migrations/0168_baseline.sql`, `internal/store/postgres/migrations/0168_baseline.sql`, `internal/store/sqlite/queries.sql`, `internal/store/postgres/queries.sql`, `internal/db` (generated)
- `internal/store/sqlite/sessionkeys.go` (NEW), `internal/store/postgres/sessionkeys.go` (NEW), `internal/store/sqlite/session_keys_test.go` (NEW), `internal/store/postgres/session_keys_test.go` (NEW)
- `pkg/backup/coverage.go`, `internal/store/sqlite/backup_columns.go`, `internal/store/postgres/backup.go`, `pkg/store/storetest/backup_test.go`
- `internal/api/server/sessionkeys.go` (NEW), `internal/api/server/sessionkeys_test.go` (NEW), `internal/api/server/server.go`, `internal/api/server/operations.go`, and the keyed `Config{` literals of task 2.7
- `pkg/session/keyrotation_setting.go` (NEW, the declaration of `session.keyRotationDays`), `pkg/dustpan` (wiring), `internal/api/apidesc/openapi.json` (generated), `docs/guides/session-keys.md` (NEW), `GLOSSARY.md`, `e2e/e2e_test.go`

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

- **ADR 297** (owner direction of 31 October 2026, so owner-tagged; "Changed by": ADR 301 extends decision 1, ADR 333 extends decision 4; neither touches decisions 9 to 11 or 21; Current rule: "this ADR, with ADR 301, 333").
  - Decision 9: "The seal is AES-256-GCM from the Go standard library, with a random 96-bit nonce. The associated data holds the format version, the name of the cookie (or `dpop-nonce`) and the key ID". "When its count passes 2^27, it adds a new version at once". This change implements it.
  - Decision 10: "A session key version is a random 256-bit key, with an ID with the prefix `sk-`. The key-encryption key wraps each version (ADR 217) … No key comes from another key, as ADR 217 says. Only the sealer opens a version, and its keys never leave the memory of the process." **Conflict:** the purpose keys come from a version. The owner decision of 2026-12-16 changes this line for the purpose keys only. The versions stay random, and no version comes from another key. The purpose keys stay in the memory of the process, and only `pkg/session` reads a version.
  - Decision 11: "The period is a setting (`session.keyRotationDays`), and the API shows its effective value." "Each change writes an audit entry." "A backup holds no session key version, and a restore makes a new ring." This change implements it.
  - Decision 21: "`session:key-added`, `session:key-retired`, `session:keys-rotated`." This change writes these three.
- **ADR 217** (owner-tagged: the title carries "(owner)"; "Changed by": ADR 220 changes decision 18 only; Current rule: "this ADR, with ADR 220"). Decision 1: "A namespace key version is a random 256-bit key. The server never derives one key from another key." **Conflict:** the same as ADR 297 decision 10. The owner decision of 2026-12-16 allows the purpose keys of this change. The sentence of ADR 217 stays true for namespace keys, data keys and item keys. Note: `pkg/secret/stream.go:134` already derives a stream key with HKDF; this change does not change that code.
- **ADR 250** (no owner tag; "Changed by": ADR 382 extends decision 3, ADR 396 extends decision 5). The five steps for each input: the design gives one layer table and one hostile test for each step and each layer (design, "Defense in depth").
- **ADR 364**: no custom analyzer and no new tool. The design uses unexported fields and constructors.
- **ADR 362**: a stored reference uses the stable ID. A token names the key ID, which never changes and is never reused.
- **ADR 15**: the owner made the decision, so no RFC is needed. The decision is not yet in an ADR: see "Open questions".

The owner decision of 2026-12-16 resolves the two conflicts above in direction. This change writes no ADR (the lead's instruction). The change of the two ADRs is the one open question below, and task 0.2 makes the derivation tasks wait for it.

## Open questions

1. Who decides: the owner. Does an ADR change ADR 297 decision 10 ("No key comes from another key, as ADR 217 says") and ADR 217 decision 1 ("The server never derives one key from another key") so that a purpose key comes from a session key version? The owner chose this derivation on 2026-12-16, and the lead asked the owner to change those ADRs. Until the owner answers, this change is not spec-ready, and task 0.2 holds the purpose-key tasks.

Considered and answered:

- Is a session key a secret in a backup? No. ADR 297 decision 11: a backup holds no version and a restore makes a new ring.
- Does this change issue a cookie? No. `session-fresh-cookie` does.
- Must the ring and the move of the console sessions land together? No. ADR 297 decisions 10 and 11 describe the ring alone (quoted above).
- Which version gives the signing key of a purpose? The version that seals now (owner, 2026-12-16).
- Which versions give a verifying key? Each version that is not retired, also a version that does not seal yet (owner, 2026-12-16). A version before its `SealsFrom` opens and verifies, as for cookies (ADR 297 decision 11).
- Does `retireAll` end the signed URLs? Yes. It retires each earlier version, so each token that names one fails at once. The docs page says so.
- Does a derived key use up the seal budget of decision 9? No. A purpose key is an HMAC key, with no nonce. Only a seal adds to the count.
- Can a new use pick its own label? No. The labels are a closed set in `pkg/session`. A new use adds a label in its own change, with the tests of the design.
- Which action guards the routes? `server:manage-sign-in`, the code name of the action of ADR 297 decision 11 (evidence above).
- What is the range of `session.keyRotationDays`? 1 to 30. The budget of ADR 297 decision 9 is computed for 30 days, and the ADR says that a larger installation sets a shorter period, never a longer one.

The adversarial second pass (project rule 6) by a model of another provider has not run. The author's own pass added: a token that a consumer builds in the cookie form `v1.<key ID>.<base64url>`, a MAC of one purpose given to another purpose, a zero `Purpose` value, a label equal to a cookie name, a verify during the on-demand reload limit, a signing key asked for before the first version seals, and a key ID with the right prefix and the wrong length. Each one is a scenario and a test below.
