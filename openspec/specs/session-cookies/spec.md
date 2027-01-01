# session-cookies Specification

## Purpose
The server seals the cookies of a console session with a ring of session keys. It rotates and retires each key version, keeps no version in a backup, and derives the purpose keys of other features from the ring. A sign-in puts its fresh fact in the sealed access cookie. The request of a sign-in through an identity provider is in a sealed cookie too.

## Requirements

### Requirement: The server keeps a ring of session keys

The server SHALL keep each session key version random, wrapped by the key-encryption key, in SQL, and SHALL refuse to start when a stored version does not unwrap. A new version SHALL open at once and seal after its `SealsFrom`. The ring SHALL rotate each `session.keyRotationDays` days, at the seal count of a replica, and on `retireAll`. Each change SHALL write an audit entry: `session:key-added`, `session:key-retired` or `session:keys-rotated`.

#### Scenario: Start with no ring
- **WHEN** the server starts and no version exists
- **THEN** it makes the first version, which seals at once, and writes `session:key-added` with the cause `first-start`

#### Scenario: Version that does not unwrap
- **WHEN** a stored version does not unwrap
- **THEN** the server stops at the start and the error names the key ID and the wrapper ID, and holds no key material

#### Scenario: Wrapped version moved to another ID
- **WHEN** the ciphertext of one version is stored under the ID of another version
- **THEN** the version does not unwrap and the server stops at the start

#### Scenario: Rotation after the period
- **WHEN** the version that seals is older than `session.keyRotationDays` days at a reload
- **THEN** the replica adds a version that seals 5 minutes later and writes `session:key-added` with the cause `period`

#### Scenario: Rotation at the seal count
- **WHEN** one replica makes more than 2^27 seals with one version
- **THEN** the replica adds a version at once and writes `session:key-added` with the cause `seal-count`

#### Scenario: Two replicas over one store
- **WHEN** two replicas share one store and one of them adds a version
- **THEN** each replica opens the cookies of the other, and neither seals with the new version before its `SealsFrom`

#### Scenario: Two replicas add at the same time
- **WHEN** two replicas add a version at the same time
- **THEN** both versions are stored, each replica names the one created last as the newest, and the other one seals at most until the newest seals

#### Scenario: Retire all
- **WHEN** an administrator with `server:manage-sign-in`, a reason and the fresh step that the policy requires rotates with `retireAll`
- **THEN** each earlier version retires, the server writes `session:keys-rotated` and `session:key-retired` with the cause `retire-all`, and each cookie and each purpose key that names an earlier version fails within one reload interval

### Requirement: A sealed value opens only as its kind

The sealer SHALL seal with AES-256-GCM and a random 96-bit nonce, and the associated data SHALL name the format version, the cookie name (or `dpop-nonce`) and the key ID, and the connection ID for a Git host token cookie. A value of one kind SHALL NOT open as another. A value over 4096 bytes, or with a key ID outside the form `sk-` and 20 lowercase letters and digits, SHALL be refused before the open.

#### Scenario: Value of another kind
- **WHEN** a refresh cookie value is given as an access cookie
- **THEN** the open fails with `ErrCookieOpen`

#### Scenario: Key ID outside the form
- **WHEN** a value names the key ID `sk-AAAA`
- **THEN** the open fails with `ErrCookieMalformed` and the ring does not reload

#### Scenario: Value over the limit
- **WHEN** a value of 4097 bytes is given to an open
- **THEN** the open fails with `ErrCookieMalformed` before any decrypt

### Requirement: The ring gives a purpose key for each declared purpose

The ring SHALL give, for a declared purpose, a signing key from the version that seals now and a verifying key from each version that is not retired. Each purpose key SHALL be HKDF-SHA-256 of its version with the purpose label as the info and no salt, and the server SHALL NOT store it. A purpose key SHALL give a MAC only over the purpose label, the key ID and the payload.

#### Scenario: Sign and verify with one version
- **WHEN** a caller signs a payload with the signing key of `opendustpan plugin-download-url v1` and verifies it with the verifying key of the same purpose and key ID
- **THEN** the verify succeeds

#### Scenario: Verify after a rotation
- **WHEN** the ring adds a version after a signature and the earlier version is not retired
- **THEN** the verifying key of the earlier key ID still verifies the signature, and the signing key names the new version after its `SealsFrom`

#### Scenario: MAC of another purpose
- **WHEN** a MAC made with the key of `opendustpan plugin-download-url v1` is verified with the key of the purpose of the tests only and the same key ID
- **THEN** the verify fails with `ErrPurposeMAC`

#### Scenario: Retired or unknown key ID
- **WHEN** a caller asks for the verifying key of a retired version or of an unknown key ID of the right form
- **THEN** the ring answers `ErrPurposeKeyUnknown`

#### Scenario: Seal-to-retire gap
- **WHEN** a consumer reads `SealToRetire` of the port
- **THEN** it gets 7 days (`session.MaxLengthBound`), the same value as `rotation.sealToRetireSeconds` of `GET /api/dustpan/v1/session-keys`

#### Scenario: Zero purpose
- **WHEN** a caller asks for a key with the zero `Purpose`
- **THEN** the ring answers `ErrInvalid`

#### Scenario: No version seals yet
- **WHEN** a caller asks for a signing key and no version seals at that time
- **THEN** the ring answers `ErrNoSealingKey`

#### Scenario: Key in a formatted output
- **WHEN** a purpose key is formatted with `%v`, `%#v`, `%+v` or `slog`
- **THEN** the output holds the purpose label and the key ID only

### Requirement: The purposes are a closed set and keys stay in the package

Only `internal/sessionkeysvc` SHALL declare a purpose, and no purpose label SHALL be a cookie name or `dpop-nonce`. No method SHALL return the bytes of a version or of a purpose key.

#### Scenario: Labels of the declared purposes
- **WHEN** the test reads `sessionkeysvc.Purposes()`
- **THEN** it gets `opendustpan plugin-download-url v1` only, each label matches `^opendustpan [a-z][a-z0-9-]{2,40} v[1-9][0-9]*$`, and none is a cookie name or `dpop-nonce`

### Requirement: A session value and a URL token never stand for each other

A sealed session value SHALL NOT verify as a MAC of a purpose key, and a payload and MAC of a purpose key SHALL NOT open as a sealed session value, also when the caller puts them in the form `v1.<key ID>.<base64url>`. A purpose key SHALL differ from its version and from the key of each other purpose.

#### Scenario: Cookie as a token
- **WHEN** the parts of a sealed access cookie are given as the payload and the MAC of a verifying key of the same key ID
- **THEN** the verify fails with `ErrPurposeMAC`

#### Scenario: Token as a cookie
- **WHEN** a payload and its MAC of a purpose key are put in the form `v1.<key ID>.<base64url>` and given to each Open method of the sealers
- **THEN** each open fails with `ErrCookieOpen` or `ErrCookieMalformed`

#### Scenario: Keys differ
- **WHEN** the test derives the keys of each purpose from one version
- **THEN** no two keys are equal, and none is equal to the version

### Requirement: A 401 says that a session ended by time

The server SHALL answer 401 with the code `session.ended-by-time` to a request with the cookie of a session that ended only because of its idle limit or its maximum length. The request SHALL authenticate nobody. For each other cause, the server SHALL answer the code `auth.unauthenticated` with one same body, also when the session is past its time too.

#### Scenario: Idle session
- **WHEN** a request comes with the cookie of a session that nobody used for the idle limit
- **THEN** the answer is 401 with the code `session.ended-by-time`

#### Scenario: Session at its maximum length
- **WHEN** a request comes with the cookie of a session that people used until its maximum length
- **THEN** the answer is 401 with the code `session.ended-by-time`

#### Scenario: Other cause and past the time
- **WHEN** a session ended by a sign-out, by the end of all sessions of the person or because the person is disabled, and it is past its time too
- **THEN** the answer is 401 with the code `auth.unauthenticated`

#### Scenario: Cookie that names no session
- **WHEN** a request has no cookie, a damaged cookie or the cookie of an unknown session
- **THEN** the body is the same as for each other cause with the code `auth.unauthenticated`

### Requirement: A superseded version retires

A version that the next version superseded SHALL retire after the longest maximum length of a session that the setting allows plus one reload interval, and the server SHALL stop opening it and giving its purpose keys at that time in memory, whatever the result of the write that records the retirement, and SHALL retry a failed write. The server SHALL write `session:key-retired` with the cause `superseded` when the write succeeds.

#### Scenario: Superseded version retires
- **WHEN** a version was superseded for longer than the longest maximum length plus one reload interval
- **THEN** the server retires it, writes `session:key-retired`, and a cookie or a purpose key that names it fails

#### Scenario: Retire write fails
- **WHEN** the retire write fails with a store error
- **THEN** the version does not open, the server logs the error with no key material, and the next reload writes the retirement again

### Requirement: The API shows the ring and its effective rotation values

`GET /api/dustpan/v1/session-keys` SHALL show, to a holder of `server:manage-sign-in`, each version that is not retired with its key ID, state and times, the effective rotation values of the API contract in `design.md`, and the declared purpose labels. No answer SHALL hold a key, a wrapped key or a wrapper ID.

#### Scenario: Read the ring
- **WHEN** a holder of `server:manage-sign-in` reads `GET /api/dustpan/v1/session-keys`
- **THEN** the answer is 200 with the versions, `rotation.periodDays` 30 with `periodLayer` `default` on a new installation, and the purpose `opendustpan plugin-download-url v1`

#### Scenario: Read without the action
- **WHEN** a token without `server:manage-sign-in` reads the ring
- **THEN** the answer is 403 `access.denied`, and the server writes the denial entry

#### Scenario: Rotate with no reason
- **WHEN** an administrator rotates with an empty reason
- **THEN** the answer is 400 `session.reason-required`, and the ring does not change

### Requirement: The rotation period is a setting with a visible value

`session.keyRotationDays` SHALL accept a whole number from 1 to 30, with the default 30, and SHALL show its effective value and layer in `GET /api/dustpan/v1/settings`.

#### Scenario: Period outside the range
- **WHEN** an administrator sets `session.keyRotationDays` to 31
- **THEN** the answer is 400 `settings.value-invalid`, and the setting does not change

#### Scenario: Effective default
- **WHEN** an administrator reads `GET /api/dustpan/v1/settings` on a new installation
- **THEN** `session.keyRotationDays` shows 30 with the layer of a default

### Requirement: A restore ends the ring

At each reload, the ring SHALL drop from memory each version that the store does not list. When the store lists no version, the ring SHALL add a version that seals at once and SHALL write `session:key-added` with the cause `restore`.

#### Scenario: Restore ends the ring
- **WHEN** a restore empties the store of a running ring
- **THEN** within one reload interval, a cookie of an earlier version fails with `ErrCookieKeyUnknown`, a MAC of an earlier version fails with `ErrPurposeKeyUnknown`, and `SigningKey` names a new key ID

### Requirement: A stale ring fails closed

When the last successful reload of a replica is more than 5 minutes old, the ring SHALL refuse each seal, open, signing key and verifying key with `ErrRingStale`.

#### Scenario: Store unreadable for more than 5 minutes
- **WHEN** each reload fails for 5 minutes and 1 second
- **THEN** a seal, an open, `SigningKey` and `VerifyingKey` fail with `ErrRingStale`, and the first successful reload ends the refusal

### Requirement: The server does not start without a key-encryption key

`sessionkeysvc.NewRing` SHALL refuse a nil wrapper with `ErrInvalid`, so the server never runs without a ring.

#### Scenario: No wrapper
- **WHEN** `NewRing` gets a nil wrapper
- **THEN** it answers `ErrInvalid` and makes no version

### Requirement: Key material stays out of backups and output

A backup SHALL hold no session key version. No log record, error, audit entry or route body SHALL hold a key, a wrapped key, a purpose key or a part of any of them.

#### Scenario: Export of a ring
- **WHEN** the server exports a backup of a database with a ring
- **THEN** the archive holds no key ID, wrapped key or wrapper ID of a version

### Requirement: Retire all follows the fresh-step policy

The fresh step of `retireAll` SHALL follow the fresh-step policy of the installation through `freshstep.Guard`.

#### Scenario: Retire all with the fresh-step setting off
- **WHEN** the installation does not require a fresh step and an administrator with the action and a reason rotates with `retireAll`
- **THEN** the rotation succeeds with no fresh step

#### Scenario: Retire all with the fresh-step setting on
- **WHEN** the installation requires a fresh step and the caller has none
- **THEN** the answer is 403 `mfa.fresh-step-required`, the ring does not change, and the server writes the denial entry

### Requirement: A sign-in carries its fresh fact in a sealed cookie

At each sign-in that starts a console session of a person, the server SHALL set the access cookie with the kind and the time of the fresh authentication of this sign-in, and the time of the last MFA step. A method that gives no step SHALL leave them empty. A request SHALL never change them. The server SHALL read the cookie only after the stored session authenticated the request, and SHALL use its fact only when the principal, the generation and the sign-in time match the stored session.

#### Scenario: Passkey sign-in
- **WHEN** a person signs in with a passkey
- **THEN** the access cookie has the kind `passkey` and the time of the sign-in

#### Scenario: Cookie of another person
- **WHEN** a request has the stored session of one person and the access cookie of another
- **THEN** the request has no fresh fact and the request itself is not refused

#### Scenario: Re-issue
- **WHEN** a request near the expiry gets a new access cookie
- **THEN** the kind and the times are the same as before

#### Scenario: Re-issue of an unbound cookie
- **WHEN** a request has an access cookie that does not match the stored session
- **THEN** the server does not re-issue it

### Requirement: A renewal carries no fresh fact

A renewal of a session after a change of a credential is not a sign-in and SHALL set an access cookie with no fresh fact. The renewal SHALL keep the ID, the start and the sign-in time of the session. It SHALL NOT give a session that ended a new cookie.

#### Scenario: Renewal after a password change
- **WHEN** a person changes a password and the session renews
- **THEN** the new access cookie has no kind and no times

#### Scenario: Sign-out during the change
- **WHEN** the session ends after the change and before its renewal
- **THEN** the session stays ended and the audit log has a denied entry of the renewal

### Requirement: An unreliable SSO time gives no fact

An SSO authentication time that is unknown, in the future or older than the freshness window SHALL give no fact.

#### Scenario: SSO time in the future
- **WHEN** the provider gives an authentication time in the future
- **THEN** the access cookie has no kind and no times

### Requirement: The fresh fact is readable

`GET /api/server/session` SHALL answer the fresh fact of the request: `freshKind` and `freshAt`, an empty kind and a null time for no fact.

#### Scenario: Read the fact after a passkey sign-in
- **WHEN** a person who signed in with a passkey reads `GET /api/server/session` with both cookies
- **THEN** the answer has `freshKind` `passkey` and the time of the sign-in

### Requirement: The sign-in request is in a sealed cookie

The start of a sign-in through a redirect SHALL seal its request into the cookie `__Host-dustpan_signin`, with `SameSite=Lax` and a life of 10 minutes. The server SHALL store no sign-in request. The cookie SHALL hold the SHA-256 digest of the state and never the state.

#### Scenario: Start and callback
- **WHEN** a browser starts a sign-in and comes back from the identity provider with its cookie
- **THEN** the server signs the person in, deletes the cookie and redirects to the return path of the start

#### Scenario: Return path that does not fit
- **WHEN** a start names a return path over 1024 bytes, or one that does not fit in the sealed cookie
- **THEN** the answer is 400 and sets no cookie

#### Scenario: Key ring that fails at the start
- **WHEN** the key ring cannot seal
- **THEN** the start fails and sets no cookie

### Requirement: A callback finishes only its own sign-in

The callback SHALL compare the digest of the `state` query parameter with the digest in the cookie in constant time. It SHALL refuse a difference, another provider, and a cookie that is missing, changed or expired. It SHALL answer 400, start no session and write an audit entry with the reason.

#### Scenario: Cookie of another sign-in
- **WHEN** a callback carries the cookie of another start
- **THEN** the answer is 400 and the audit entry has the reason `callback does not match the sign-in request`

#### Scenario: Callback sent twice
- **WHEN** a copy of the callback URL and of the cookie comes again after the sign-in
- **THEN** the server sends no second token request for the state, the answer is 400 and no session starts

#### Scenario: Key ring that fails at the callback
- **WHEN** the key ring cannot open the cookie
- **THEN** the callback is refused

### Requirement: Callbacks stay in the sign-in budget

The callback SHALL take one unit of the sign-in budget of the client address before it calls the identity provider. It SHALL give the unit back when the sign-in works, and SHALL keep it when the sign-in fails. Each server SHALL send at most one token request for each state that it remembers. It SHALL remember a used state until the sign-in request expires, except after a restart and when it holds 100,000 younger ones.

Each server SHALL have at most 64 token requests open at once for each identity provider. A callback over the limit SHALL wait up to 3 seconds for a place, in the order of arrival. A callback that gets no place SHALL answer 503 with the code `sign-in.provider-busy` and `Retry-After`, and SHALL give its unit of the budget back. The metric `dustpan_signin_exchange_limit_total` SHALL count both.

#### Scenario: Many callbacks at once
- **WHEN** an address sends more callbacks at once than its budget holds, and each has a wrong code
- **THEN** the callbacks in the budget reach the identity provider, at most 4 others at a time wait 1 second and then reach it, and each other one gets 429

#### Scenario: Sign-ins that work
- **WHEN** an address finishes more sign-ins than its budget holds, and each one works
- **THEN** no callback is refused for the budget

#### Scenario: Many callbacks from one start
- **WHEN** 20 callbacks with one state and one cookie come at once
- **THEN** one of them reaches the identity provider, and each other one gets 400 with the reason `sign-in value was used before`

#### Scenario: Provider that is busy
- **WHEN** 64 token requests to one identity provider are open and a callback for it comes
- **THEN** the callback waits, and callbacks for other providers continue

#### Scenario: Place that comes free
- **WHEN** a token request ends or times out while callbacks wait
- **THEN** the callback that waited longest gets the place at once

#### Scenario: Provider that stays busy
- **WHEN** no place comes free in 3 seconds
- **THEN** the answer is 503 with the code `sign-in.provider-busy`, the audit entry has the reason `identity provider is not available`, and the budget of the address does not change
