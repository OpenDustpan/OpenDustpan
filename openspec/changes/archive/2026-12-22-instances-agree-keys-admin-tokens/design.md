## Context

Each process reads its signing key, its verify keys and its admin tokens from its own files and environment. Nothing compares them. A comparison between processes needs a list of the live processes, and the project decided to have none. So each start compares itself with one record of the installation.

## Decisions

1. **The rule for the signing key: know every recorded key.** The record holds each public key that a start signed with. A start passes when each recorded key is its own key or one of its verify keys. Then it adds its own key when the record does not hold it. No key is "the current key". So an old replica that restarts cannot move the record back, because the record has nothing to move. An intentional return to an earlier key is a start with a recorded key.
2. **The rule for the tokens: one token, one position.** The record holds, for each position, a verifier of each token that the position had. A token that is recorded for another position refuses the start. A token that is not recorded is a replacement: the start adds it to its position. A unique key on the verifier makes two positions for one token impossible in the database too, also for a caller that skips the check.
3. **One transaction under one lock.** One port method, `RecordStart`, takes the key, the tokens and the salt of a start. The store reads the record, calls the check of the domain package for all parts, and only then writes the rows and appends the audit entries, in one transaction. So a refusal of one part leaves no other part behind. The verifiers need the salt before the transaction, because Argon2id is too slow for a transaction with a lock. So the start reads the salt first, or makes one, and `RecordStart` compares it with the stored row. When another start stored its salt in between, the start computes its verifiers again, at most 3 times. On PostgreSQL, the first statement takes the advisory lock of the audit scope `@server`. On SQLite, the write lock of the database does the same. So two starts at the same time run one after the other, and the second one sees the row of the first one.
4. **The verifier.** The server cannot know that a token is random: it checks only that a token has 32 bytes. So the verifier is Argon2id with the default parameters of the password hashes, over the SHA-256 of the token, with one random salt of 16 bytes for the installation. A reader of the database pays the cost of one Argon2id for each guess, and a table that was made before does not help. One salt, not one for each row, gives one hash for each token at a start, not one for each token and row. The cost of one salt: a reader can test one guess against all rows at once. The rows are few, and a random token of 32 bytes cannot be guessed. The salt and the parameters are stored in one row, so a later change of the default parameters does not change the verifiers. The verifier leaves the store in no list, no API answer, no log line and no audit entry: the type that the list returns has no field for it. A backup of OpenDustpan leaves the control tables out. A dump of the database and a copy of the SQLite file hold the salt and the verifiers.
5. **Bounds.** A list holds at most 32 tokens (`identity.MaxStaticTokens`). A position keeps the verifiers of its last 8 tokens. When a position gets one more, the start drops the oldest one, and the audit entry names the dropped row. A dropped token that comes back counts as new.
6. **Two comparisons at the start.** The first step of the start compares without a lock and writes nothing (`CompareStart`). The last step compares again under the lock and records what is new (`RecordStart`). One comparison is not enough. As the last step only, it comes after steps that change what all instances use: the claim of the kind, the first session key, the migration, the pending change and the maintenance mode of the audit chain, the records of the state write gates and of the address allowlist, and the issuer of each sign-in provider. A refused start left these changes, and a wrong issuer blocked the correct instance. As the first step only, it leaves its key in the record when a later step refuses. The second comparison uses the verifiers of the first one, so a start hashes its tokens one time. Another start can change the record between the two comparisons. Then the second one refuses, and the writes of the steps before it stay. `Run` loads the TLS files before the start steps. `serve` binds its address before the start steps, as it does for the check of the key-encryption key. `serve` answers no request before all start steps passed, also not `/health/live`. The handler that a program mounts itself answers 503, except for `GET /health/live`. The bind stays first, because a second process on the same address must fail before it replaces the instance row of the first one.
7. **Records.** A start that adds or drops a row writes one entry with the outcome `success`, in the same transaction. A refused start writes one entry with the outcome `denied`. A refusal never becomes a start because its entry failed. A server with no audit store writes a warning in its log.
8. **No structure makes the check needless.** For the token, the subject could come from the token and not from its position. Then a replaced token would get a new subject and lose its locks. For the key, no structure helps: each process must hold the file. So a check is needed, and a removal test covers each guard.
9. **No unsafe repair.** The server does not trust a recorded public key by itself. If it did, a person who can write to the database could add a key and sign a false checkpoint. The refusal shows the key, and the operator decides. The error and the docs page say to compare the key ID with the start log of the named instance first. The error shows at most 4 keys, so a record with many rows gives a short text.
10. **A lost salt refuses.** Without its salt, a recorded verifier matches no token, and each token would count as new. So the check would stop with no sign. A verifier holds its salt and its cost, so the start compares both with the stored row and needs no other column. The server does not repair this by itself. The guide has the statements for both databases. They write no audit entry. They delete the salt first: a start between the two statements then finds tokens with no salt and refuses. In the other order it would record its tokens, and the next statement would delete their salt.
11. **The key in use.** A server refuses to delete the key that it signs with, because its next checkpoint would have a key that no start compares. It cannot know the keys of the other running instances. The API description and the guide say so.
12. **Recent sign-in.** Both deletes remove a comparison, so they reduce security. They ask for a recent sign-in like the other changes of that kind.

## Layers

| Layer | Hostile input | Guard |
| --- | --- | --- |
| Domain package `pkg/installation` | A key ID that does not belong to the public key, a short key, an empty or a repeated verifier, a row name with a control character, an oversized list | `Validate` of each type |
| Store | The same values straight at the port, a stored row that a person changed | `Validate` before each write, the check of each row after each read, the constraints of the table |
| Service `pkg/dustpan` | Another key, another order, a store that fails, a wrong salt row | The refusal and the denial entry |
| HTTP handler | An ID with a slash, a quote, a control character or a wrong length, a caller with no action | An allowlist, the authorization in the route table and again in the handler |

## Contract

Package `pkg/identity`:

- `const MaxStaticTokens = 32`. `NewStaticTokens` returns `ErrTooManyTokens` for a longer list.
- `func (*StaticTokens) Verifiers(derive func(digest string) (string, error)) ([]string, error)`: calls `derive` with the SHA-256 of each token in hexadecimal digits, in list order, and returns the results.
- `func StaticTokenSubject(position int) string`: the subject of a position.
- `func (Chain) Verifiers(derive func(digest string) (string, error)) ([]string, error)`: the verifiers of the first authenticator of the chain that has them, else nil.

Package `pkg/audit`:

- `func (*Signer) PublicKeys() []ed25519.PublicKey`: its own key and the verify keys, in the order of the key IDs.

Package `pkg/localuser/argon2id`:

- `func (*Hasher) HashWithSalt(ctx context.Context, password string, salt []byte, p localuser.HashParams) (localuser.PasswordHash, error)`: returns `localuser.ErrInvalid` for a salt whose length is not `p.SaltBytes`, and the errors of `Hash`.

Package `pkg/installation`:

- `type SigningKey struct { RecordedAt time.Time; ID, PublicKey, RecordedBy string }`. `PublicKey` is standard base64.
- `type SigningKeyUse struct { PublicKey string; Accepts []string; Instance string }`.
- `type RecordedToken struct { RecordedAt time.Time; ID, RecordedBy string; Position int }`.
- `type StoredToken struct { RecordedToken; Verifier string }`.
- `func (SigningKeyUse) Check([]SigningKey) (add bool, err error)` and `func (TokenUse) Plan([]StoredToken, time.Time) (TokenPlan, error)`: the checks that both stores call.
- `type TokenUse struct { Verifiers []string; Instance string; Hashing TokenHashing }`. The index 0 is position 1. Each verifier must have the salt and the cost of `Hashing`.
- `type TokenHashing struct { Salt []byte; MemoryKiB, Iterations uint32; Parallelism uint8 }`.
- `const MaxTokensPerPosition = 8` and `const MaxShownKeys = 4`.
- `type StartUse struct { At time.Time; SigningKey *SigningKeyUse; Tokens *TokenUse }`. A nil part is not compared.
- `type StartRecord struct { Hashing *TokenHashing; SigningKeys []SigningKey; Tokens []StoredToken }`.
- `type StartPlan struct { SigningKey *SigningKey; Hashing *TokenHashing; Tokens TokenPlan }`: what a start adds.
- `func (StartUse) Plan(StartRecord) (StartPlan, error)`: the check that both stores call.
- `type StartEntries struct { SigningKey, Tokens audit.Entry }`.
- `type AgreementStore interface`:
  - `CompareStart(ctx context.Context, use StartUse) (StartPlan, error)`: the errors of `RecordStart`. It writes nothing and takes no lock.
  - `RecordStart(ctx context.Context, use StartUse, entries *StartEntries) (StartPlan, error)`: `*UnknownKeysError` (wraps `ErrSigningKeyUnknown`), `*MovedTokenError` (wraps `ErrTokenMoved`), `*LostHashingError` (wraps `ErrTokenHashingLost`), `ErrTokenHashingStale`, `ErrInvalidAgreement`, `ErrUnavailable`. An error leaves the record unchanged.
  - `GetTokenHashing(ctx context.Context) (TokenHashing, error)`: `ErrNoTokenHashing`, `ErrInvalidAgreement`, `ErrUnavailable`.
  - `ListSigningKeys(ctx context.Context) ([]SigningKey, error)`: `ErrUnavailable`.
  - `DeleteSigningKey(ctx context.Context, id string, e audit.Entry) error`: `ErrSigningKeyNotFound`, `ErrInvalidAgreement`, `ErrUnavailable`.
  - `ListBootstrapTokens(ctx context.Context) ([]RecordedToken, error)`: `ErrUnavailable`.
  - `DeleteBootstrapToken(ctx context.Context, id string, e audit.Entry) error`: `ErrTokenRecordNotFound`, `ErrInvalidAgreement`, `ErrUnavailable`.
- `type TokenPlan struct { Add []StoredToken; Drop, Older []RecordedToken }`. `Older` names each listed token that is not the newest one of its position.

Each method that writes also returns the error of the binary minimum. `RecordedAt` is the time that the caller gives in `StartUse.At`. The store can give the stored entry another time, from its own clock.

Package `pkg/dustpan`: `func WithAgreementStore(installation.AgreementStore) Option`. A built-in store sets it. Without it, the server compares nothing.

HTTP, each on the object `@server`, with times in RFC 3339 UTC:

| Route | Action | Answer |
| --- | --- | --- |
| `GET /api/dustpan/v1/audit-signing-keys` | `server:read-audit` | 200 `{"signingKeys":[{"id","publicKey","recordedAt","recordedBy"}]}` |
| `DELETE /api/dustpan/v1/audit-signing-keys/{id}` | `server:manage-audit` | 204. 400 `agreement.invalid-id`. 404 `agreement.not-found`. 409 `agreement.key-in-use` |
| `GET /api/dustpan/v1/bootstrap-tokens` | `server:read-settings` | 200 `{"bootstrapTokens":[{"id","subject","recordedAt","recordedBy"}]}` |
| `DELETE /api/dustpan/v1/bootstrap-tokens/{id}` | `server:manage-settings` | 204. 400 `agreement.invalid-id`. 404 `agreement.not-found` |

No route has paging or an ETag: the lists are short. While the setting `freshAuthEnabled` is on, each `DELETE` answers 403 `mfa.fresh-step-required` without a recent sign-in.

Stored schema, the same in both dialects (`BIGINT` and `bytea` on PostgreSQL, `INTEGER` and `BLOB` on SQLite). Each table is a control table:

- `audit_signing_keys`: `key_id` text primary key, `public_key` text unique, `recorded_at_ms`, `recorded_by` text.
- `bootstrap_tokens`: `id` text primary key, `position` 1 to 32, `verifier` text unique, `recorded_at_ms`, `recorded_by` text. No index on `position`: a start reads all rows, and there are at most 256.
- `bootstrap_token_hashing`: `id` 1 primary key, `salt`, `memory_kib`, `iterations`, `parallelism`.

Errors of the start:

- `--audit-verify-keys-file (DUSTPAN_AUDIT_VERIFY_KEYS_FILE): a recorded audit signing key is not known: <key ID> (recorded by <instance>): compare each key ID with the line "audit checkpoints are on" in the start log of the named instance before you trust the key, then add each public key at the end of this text as a line of that file, and start again: <public key>`. More than one public key has a space between them. The binary writes an error as one line, so the keys come last.
- `DUSTPAN_ADMIN_TOKEN or DUSTPAN_ADMIN_TOKEN_FILE: the token at position <n> is recorded for position <m> (<id>), so it would have two subjects: use the recorded order, or delete the record with DELETE /api/dustpan/v1/bootstrap-tokens/<id>, and start again`.
- A lost salt, another salt or cost, or a damaged row: the error names the table and the ID of the row, and it names the section "Repair the record" of the guide "Run several instances".
