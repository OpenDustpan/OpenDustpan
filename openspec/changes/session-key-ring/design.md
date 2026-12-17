## Decisions

- One ring for every cookie kind and every purpose. The associated data of a seal names the cookie, so a value of one kind never opens as another. The derivation info and the MAC input of a purpose key name the purpose, so a MAC of one purpose never verifies for another.
- The ring is read from SQL at the start, each minute (the reload interval) and on an unknown key ID of the right form (at most once each 10 seconds).

Numbered decisions:

1. **The ring goes in `apiserver.Config`.** internal/api/server/server.go `Config` gets the NEW field `SessionKeys *session.Ring`. The routes `GET /api/server/session-keys` and `POST /api/server/session-keys/rotate` read it. A nil ring mounts neither route, as other optional fields of `Config` do. The ring is not a field of `apiserver.SignIn`, because many handlers run with `SignIn` nil, and the session-key routes are installation routes, not sign-in routes. `pkg/dustpan/area_installation.go` sets the field from the ring that `pkg/dustpan` makes at the start (task 2.8). (lead-approved 2026-12-07)
2. **A purpose key comes from one version, with the label as the info.** (ADR 420 decisions 3 and 4) The signing key of a purpose is `hkdf.Key(sha256.New, secret = the version that seals now, salt = nil, info = the purpose label, length = 32)`. The verifying key of a key ID is the same derivation from that version, for each version that is not retired. A seal uses the version itself, never a derived key, so a cookie key and a purpose key are never the same key. The key is never stored: the ring computes it at each call (ADR 420 decision 3.4).
3. **The purpose is in the MAC input too.** (ADR 420 decision 3.6) A purpose key gives an HMAC-SHA-256 only over `label 0x00 key ID 0x00 payload`. The caller gives only the payload. So a MAC of one purpose fails for another purpose even if one key were shared, and a payload of a token never collides with a seal, whose AEAD tag is over a different associated data.
4. **The purposes are a closed set.** `session.Purpose` has one unexported field. Only `pkg/session` declares a value, one for each row of the catalog of ADR 420 decision 4 whose parent is a session key version: `PurposePluginDownloadURL` (`opendustpan plugin-download-url v1`). No function makes a `Purpose` from a string, so no label comes from input. The zero `Purpose` is refused with `ErrInvalid`. A test checks that each label matches `^opendustpan [a-z][a-z0-9-]{2,40} v[1-9][0-9]*$` and is not a cookie name, not `dpop-nonce`, and not the label of another purpose. The NEW file `pkg/session/export_test.go` declares a second purpose for the tests only (`opendustpan test-only v1`), so the tests of another purpose of the same parent run with one real purpose. A new use needs a new ADR row first (ADR 420 decision 4).
5a. **The seal-to-retire gap is readable.** `PurposeKeys.SealToRetire` gives the guaranteed gap from the last signing with a version to its retirement: `MaxLengthBound` (7 days). Design decision 8b makes this a guarantee: a replica signs with a version only while it reloaded the ring within `KeySealDelay`, so it knows each successor before that successor seals. A consumer uses it so that a consumer such as the signer of `pulumi-plugin-signed-url` refuses to start when its validity (360 seconds) is not shorter (ADR 420 decision 5: a normal rotation never ends a valid value early). The read route shows it as `rotation.sealToRetireSeconds` (604800). `rotation.retireAfterSeconds` (604860) is the time from the `SealsFrom` of the successor to the retirement, which is longer by the reload interval.
5. **The key never leaves `pkg/session`.** `session.PurposeKey` has unexported fields, and no method returns the key bytes. Its `String`, `GoString` and `LogValue` give the purpose label and the key ID only. `Ring` keeps each unwrapped version in an unexported field and gives no method that returns a version. So the only code that reads a version or a purpose key is in `pkg/session`.
6. **The sealer and the purpose keys refuse before the open.** Each key ID must match `^sk-[a-z0-9]{20}$` (the form of `ident.NewID`), checked by the NEW `session.ValidKeyID`. A key ID outside the form is `ErrCookieMalformed` for a cookie and `ErrInvalid` for a purpose key, and never starts a reload.
7. **Rotation.** The reload loop of each replica adds a version when the version that seals is older than `session.keyRotationDays` days, or when this replica's seal count of it passes `KeySealCountRotate`. Two replicas that add at the same time both succeed: the newest version is the one with the latest `SealsFrom`, then the greater ID, and the earlier one never seals (its `SealsUntil` is the `SealsFrom` of the next). The first version at an empty start seals at once, with the cause `first-start`. A rotation without `retireAll` makes a version that seals after `KeySealDelay`.
8. **Retirement.** A version retires when the time since the `SealsFrom` of its successor is more than the longest maximum length of a session that the setting allows (`session.MaxLengthBound`, 7 days, `pkg/session/policy.go:21`), plus the reload interval: 7 days and 60 seconds. The ring stops opening it and stops giving its purpose key at that time in memory, whatever the result of the write, and retries a failed write at each reload. `retireAll` adds a version that seals at once and retires each earlier version in one transaction.
8a. **A restore ends the ring.** (ADR 420 decisions 3.3 and 5) A restore empties `session_keys` while the server runs (an online restore). At each reload, the ring drops from memory each version that the store does not list, and fails closed: a cookie or a purpose key that names a dropped version gets `ErrCookieKeyUnknown` or `ErrPurposeKeyUnknown`. When the store lists no version, the replica adds one that seals at once and writes `session:key-added` with the cause `restore`. Two replicas that add at the same time both succeed, and decision 7 picks the newest; the other one is superseded and retires by decision 8. So within one reload interval of a restore, no earlier cookie opens, no earlier purpose value verifies, and `SigningKey` names a new key ID. A database restore outside the backup feature brings back an earlier ring, not an empty one; the docs page tells the operator to run `retireAll` then (ADR 297 decision 11).
8b. **A stale ring fails closed.** The ring records the time of its last successful reload. When that time is more than `KeySealDelay` (5 minutes) ago, each seal, open, `SigningKey` and `VerifyingKey` answers the NEW `ErrRingStale`, and the ring logs it at most once a minute with no key material. A replica that cannot read the store cannot see a retirement or a restore, so it does not keep using what it holds. The bound is `KeySealDelay` because a new version seals at least `KeySealDelay` after its creation (except at `retireAll` and at a restore, which retire each earlier version anyway): a replica that reloaded within that bound knows each successor before it seals, which makes the gap of decision 5a hold.
9. **The rotation setting.** `session.keyRotationDays` is an installation setting: whole number, default 30, from 1 to 30, stored in the database, applied live at the next reload. A value above 30 is refused, because the budget of ADR 297 decision 9 is computed for 30 days. The declaration lives in the NEW file `pkg/session/keyrotation_setting.go`, like `pkg/tempadmin/session_limit.go` (read only).
10. **Why a type and not a check.** The bug classes and the structure that removes each:
    - "A handler uses a key of the wrong purpose": `PurposeKey` carries its purpose, and the MAC binds it (decisions 3 and 4). No caller can make a `PurposeKey` or a `Purpose`.
    - "A key reaches a log or a response": no exported field, no method that returns bytes, redacted formats (decision 5).
    - "A sealed value verifies as a token, or the reverse": different keys (decision 2), different inputs (decision 3).
    - What stays a check: the key ID form, the length limits, the expiry, the retirement time, the seal count. Each has a removal test (tasks 1.2 to 1.5). golangci-lint `depguard` gets a rule that refuses `crypto/hkdf` outside `pkg/session` and `pkg/secret`, and refuses `golang.org/x/crypto/hkdf` everywhere, so no other package derives a key.

## Contract

```go
// pkg/session/cookie.go (NEW lines only; the ports do not change)
var ErrPurposeKeyUnknown = errors.New("purpose key names an unknown or retired session key") // NEW
var ErrPurposeMAC = errors.New("purpose MAC does not verify")                                 // NEW
var ErrNoSealingKey = errors.New("no session key seals now")                                  // NEW
var ErrRingStale = errors.New("session key ring was not reloaded within its bound")          // NEW
const RingStaleAfter = KeySealDelay                                                            // NEW
func ValidKeyID(id string) error // NEW; ErrInvalid

// pkg/session/purpose.go (NEW)
type Purpose struct{ /* unexported label */ }

var (
	PurposePluginDownloadURL = Purpose{ /* "opendustpan plugin-download-url v1" */ }
)

func (p Purpose) String() string // the label
func Purposes() []Purpose         // each declared purpose, label order

type PurposeKey struct{ /* unexported purpose, key ID, key */ }

func (k PurposeKey) Purpose() Purpose
func (k PurposeKey) KeyID() string
func (k PurposeKey) MAC(payload []byte) []byte            // HMAC-SHA256, 32 bytes
func (k PurposeKey) Verify(payload, mac []byte) error     // ErrPurposeMAC; constant time
func (k PurposeKey) String() string                       // "purpose key <label> <key ID>"
func (k PurposeKey) GoString() string                     // the same
func (k PurposeKey) LogValue() slog.Value                 // label and key ID only

// PurposeKeys is the port that a signer of a URL uses. The port writes no
// audit entry: the caller writes one for each refusal of a verify (ADR 420
// decision 6). Each method answers ErrRingStale when the ring did not
// reload within KeySealDelay.
type PurposeKeys interface {
	// SigningKey returns the key of p from the version that seals now.
	// ErrInvalid for the zero Purpose; ErrNoSealingKey when no version seals.
	SigningKey(ctx context.Context, p Purpose) (PurposeKey, error)
	// VerifyingKey returns the key of p from the version keyID.
	// ErrInvalid for the zero Purpose or a key ID outside ValidKeyID;
	// ErrPurposeKeyUnknown for a version that the ring does not hold or retired.
	VerifyingKey(ctx context.Context, p Purpose, keyID string) (PurposeKey, error)
	// SealToRetire returns the guaranteed shortest time from the last
	// signing with a version to its retirement: MaxLengthBound (7 days). A
	// signer refuses to start when its own validity is not shorter.
	// retireAll and a restore end values earlier, on purpose.
	SealToRetire() time.Duration
}

// pkg/session/keyring.go (NEW)
type Ring struct{ /* unexported */ }

type RingConfig struct {
	Store   KeyStore
	Wrapper secret.Wrapper
	Clock   func() time.Time
	Setting func(ctx context.Context) (int, error)    // session.keyRotationDays
	Logger  *slog.Logger
}

// NewRing loads the ring, makes the first version when none exists, and
// returns an error that names the key ID and the wrapper ID when a version
// does not unwrap. ErrInvalid for a nil field, also a nil Wrapper: with no
// key-encryption key the server does not start (see "No key-encryption key").
func NewRing(ctx context.Context, c RingConfig) (*Ring, error)
func (r *Ring) Sealer() Sealer
func (r *Ring) StateSealer() StateSealer
func (r *Ring) PurposeKeys() PurposeKeys
func (r *Ring) Run(ctx context.Context) error // the reload loop; returns on ctx done
func (r *Ring) Status(ctx context.Context) (RingStatus, error)
// Rotate adds a version and writes session:keys-rotated with the reason.
// ErrInvalid for an empty reason or one over 500 characters.
// e is the template of the entry: the actor fields of the request.
func (r *Ring) Rotate(ctx context.Context, retireAll bool, reason string, e audit.Entry) (RingStatus, error)

type RingStatus struct {
	Keys     []KeyStatus // newest first; no key material
	Rotation Rotation
	Purposes []Purpose
}
type KeyStatus struct {
	ID         string
	State      KeyState // "opening", "sealing", "superseded"
	CreatedAt  time.Time
	SealsFrom  time.Time
	SealsUntil time.Time // zero while it is the newest
	RetiresAt  time.Time // zero while it is not superseded
}
type Rotation struct {
	PeriodDays         int    // effective session.keyRotationDays
	PeriodLayer        string // the settings layer: "default" or "database"
	NextRotationAt     time.Time
	SealCountLimit     uint64        // KeySealCountRotate
	SealCountInstance  uint64        // seals of the sealing version on this replica
	SealDelay          time.Duration // KeySealDelay
	ReloadInterval     time.Duration // 1 minute
	OnDemandReloadMin  time.Duration // 10 seconds
	RetireAfter        time.Duration // MaxLengthBound + ReloadInterval
	SealToRetire       time.Duration // MaxLengthBound
	StaleAfter         time.Duration // RingStaleAfter
	LastReloadAt       time.Time     // this replica
}
```

`KeyStore` (`pkg/session/cookie.go:444`) does not change. Its errors: `ErrInvalid`, `ErrAlreadyExists`, `ErrKeyNotFound`, `ErrKeyRetired`, `audit.ErrInvalidEntry`. The conformance suite requires each one in `pkg/session/sessiontest/cookie.go` `RunKeyStore` (task 1.1 gives the lines).

### API

`GET /api/server/session-keys`. Action `server:manage-sign-in` on the server object. No paging (at most a few versions). No ETag.

```json
{
  "keys": [
    {"keyID": "sk-…", "state": "sealing", "createdAt": "<RFC 3339>", "sealsFrom": "<RFC 3339>"},
    {"keyID": "sk-…", "state": "superseded", "createdAt": "<RFC 3339>", "sealsFrom": "<RFC 3339>",
     "sealsUntil": "<RFC 3339>", "retiresAt": "<RFC 3339>"}
  ],
  "rotation": {
    "periodDays": 30, "periodLayer": "default", "nextRotationAt": "<RFC 3339>",
    "sealCountLimit": 134217728, "sealCountInstance": 1042,
    "sealDelaySeconds": 300, "reloadIntervalSeconds": 60,
    "onDemandReloadMinSeconds": 10, "retireAfterSeconds": 604860,
    "sealToRetireSeconds": 604800, "staleAfterSeconds": 300, "lastReloadAt": "<RFC 3339>"
  },
  "purposes": ["opendustpan plugin-download-url v1"]
}
```

- 200: the body above. A time with no value is absent. Each `…Seconds` field is whole seconds.
- 401 `auth.unauthenticated`. 403 `access.denied` with the body `forbidden`.

`POST /api/server/session-keys/rotate`. Action `server:manage-sign-in` on the server object. Request: `{"reason": "<1 to 500 characters>", "retireAll": false}`. The strict decoder of `internal/textbody` refuses an unknown field.

- 200: the body of the read, after the rotation.
- 400 `session.reason-required` (NEW): no reason, or more than 500 characters. 400 `request.body-invalid`: a body that the strict decoder refuses.
- 401 `auth.unauthenticated`. 403 `access.denied`. 403 `mfa.fresh-step-required` from `freshstep.Guard`, with `retireAll` only, when the policy requires a fresh step.

`GET /api/dustpan/v1/settings` shows `session.keyRotationDays` with its effective value and layer, as each setting.

### Audit entries

Scope `audit.ServerScope`, in the same transaction as the write:

- `session:key-added`: key ID, `sealsFrom`, cause (`first-start`, `period`, `seal-count`, `administrator`, `restore`).
- `session:key-retired`: key IDs, cause (`superseded`, `retire-all`).
- `session:keys-rotated`: the actor, the reason, `retireAll`, the new key ID, the retired key IDs.

No entry holds a key, a wrapped key or a part of either.

### Schema

SQLite (`internal/store/sqlite/migrations/0168_baseline.sql`):

```sql
CREATE TABLE session_keys (
    id             TEXT    NOT NULL PRIMARY KEY,
    wrapper_id     TEXT    NOT NULL,
    ciphertext     BLOB    NOT NULL,
    created_at_ms  INTEGER NOT NULL,
    seals_from_ms  INTEGER NOT NULL,
    seals_until_ms INTEGER,
    retired_at_ms  INTEGER,
    CHECK (seals_from_ms >= created_at_ms)
) STRICT;
CREATE INDEX session_keys_open ON session_keys (seals_from_ms DESC, id DESC) WHERE retired_at_ms IS NULL;
```

PostgreSQL (`internal/store/postgres/migrations/0168_baseline.sql`): the same columns with `text`, `bytea` and `bigint`, the primary key on `id`, the same check and the same partial index.

The associated data of the wrap is `"session-key" 0x00 key ID`, so a wrapped version moved to another row does not unwrap.

### No key-encryption key

The server never runs without a ring, because it never runs without a key-encryption key:

- `opendustpan serve` refuses to start with no key-encryption key, before it opens the database (`cmd/opendustpan/main.go:930`, `requireDecisions`, the error `errNoKey`).
- `dustpan.NewServer` refuses to build with no wrapper (`pkg/dustpan/dustpan.go:1967`, `ErrMissingOption`).
- `session.NewRing` refuses a nil `Wrapper` with `ErrInvalid` (defense in depth: the two checks above stay, and this one does not rely on them).

So no route answers "no key configured" for a session cookie or a purpose key: that state does not exist.

## Defense in depth

One table for each layer. Each row is a hostile test that sends the input straight to that layer, as if each other layer had failed.

**Sealer and state sealer** (`pkg/session/sealer_test.go`, and `sessiontest.RunSealer`, `RunStateSealer`):

| Step | Check | Hostile case |
|---|---|---|
| Boundary | length at most 4096, form `v1.<key ID>.<base64url>`, `ValidKeyID` | 4097 bytes, `v2.`, key ID `sk-AAAA`, bad base64 |
| Encode or contain | AEAD with the cookie name and key ID in the associated data; strict JSON | value of another kind, another key ID in the text, unknown field, duplicate field, a MAC token in the cookie form |
| Limit | plaintext at most 2048 bytes, expiry | 2049-byte plaintext, expired access cookie |
| Authorize at use | a retired version never opens | a cookie of a retired version |
| Fail closed | each error is one sentinel; no error holds the value | an error text holds no byte of the value |

**Purpose keys** (`pkg/session/purpose_test.go`, and `sessiontest.RunPurposeKeys`):

| Step | Check | Hostile case |
|---|---|---|
| Boundary | `ValidKeyID`, a declared purpose | zero `Purpose`, key ID with the right prefix and the wrong length |
| Encode or contain | HKDF info and MAC input carry the label | a MAC of `opendustpan plugin-download-url v1` given to the purpose of the tests only; a sealed cookie value as a payload and a MAC; the derived key differs from the version and from each other purpose |
| Limit | MAC length exactly 32 | a 31-byte and a 33-byte MAC |
| Authorize at use | a retired or unknown version gives no key | key ID of a retired version, of an unknown version |
| Fail closed | `ErrPurposeMAC` on each mismatch; no key in a format | `%v`, `%#v`, `%+v` and `slog` of a key |

**Ring** (`pkg/session/keyring_test.go`):

| Step | Check | Hostile case |
|---|---|---|
| Boundary | each stored version unwraps with its associated data | a version that does not unwrap; a ciphertext moved to another ID |
| Contain | the version stays in an unexported field | `TestNoKeyMaterialInOutput` |
| Limit | seal count, period, on-demand reload at most each 10 seconds | 2^27 + 1 seals; 100 unknown key IDs in 10 seconds give one reload |
| Fail closed | a version absent from the store is dropped; a stale ring refuses | empty the store under a running ring; make each reload fail for 5 minutes and 1 second |
| Authorize at use | a version past the retire time stops opening in memory | the retire write fails; the version still does not open |
| Fail closed | a version that seals early is refused | a version before its `SealsFrom` does not seal and does not sign |

**Store** (`sessiontest.RunKeyStore`, both dialects):

| Step | Check | Hostile case |
|---|---|---|
| Boundary | `ValidKeyID`, `SealsFrom` not before `CreatedAt` | an ID outside the form, a time out of order |
| Contain | placeholders only | an ID with `'` and `;` is refused, never run |
| Limit | the newest version never retires | retire of the newest |
| Fail closed | the audit entry in the same transaction | an entry that fails validation changes nothing |

**Route** (`internal/api/server/sessionkeys_test.go`):

| Step | Check | Hostile case |
|---|---|---|
| Boundary | strict body, reason 1 to 500 | unknown field, 501-character reason |
| Contain | no key material in the body | the body holds no wrapped key and no wrapper ID |
| Limit | `retireAll` through `freshstep.Guard` | the setting on with no fresh step |
| Authorize at use | `server:manage-sign-in` at the handler | a token with `server:read-settings` only |
| Fail closed | a denial writes its audit entry | the entry with the outcome denied |

## Risks

- A nonce collision after 2^32 seals of one version. The seal count of ADR 297 decision 9 adds a version at 2^27 on a replica.
- `retireAll` ends each signed URL at once, not only the sessions (ADR 420 decision 5). The docs page and the answer of the rotate route say so.
- The token prefix of a purpose must differ from the prefix `v1.` of a sealed session value (ADR 420 decision 3.6). The consumer change owns its token format; the ring cannot check it. `pulumi-plugin-signed-url` uses `pu1.`. The tests of decision 3 still send a MAC token in the form `v1.<key ID>.<base64url>` to each Open method, so a consumer that gets the prefix wrong cannot confuse the server.
- A stale ring (decision 8b) refuses each request that needs a cookie or a purpose key while the store cannot be read for more than 5 minutes. Each such request reads the store for the principal anyway (ADR 297 decision 2), so the refusal adds no new outage.
