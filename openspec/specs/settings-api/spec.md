# settings-api Specification

## Purpose
The settings API gives operators and namespace administrators one REST surface to read effective settings and to patch them. Each read shows the effective value, its source layer, its lock state, and the revision. Each patch applies atomically, checks the revision, writes audit entries, and requires idempotency and a fresh step for weaker changes. It stops at static-only keys, which only the local configuration sets.

## Requirements

### Requirement: Read effective settings

When a principal with the read action reads the settings of a scope, the server SHALL answer each declared setting with its effective value, its source layer, its locked flag and the resource revision.

#### Scenario: Read installation settings
- **WHEN** a principal reads the installation settings
- **THEN** each key answers with value, source, locked flag and the revision

#### Scenario: Refuse without action
- **WHEN** a principal with no grant reads the namespace settings
- **THEN** the server answers 403 and shows no key

### Requirement: Show the effective value of a size limit

The declared default of a size limit SHALL be the value that the server applies when no layer sets the limit. The value 0 SHALL stay valid and SHALL mean the same as that default.

#### Scenario: Read an unset size limit
- **WHEN** a principal reads the installation settings and no layer sets `max-body-bytes-in-flight`
- **THEN** the key answers 134217728 with the source default

### Requirement: Atomic patch

When a principal patches a settings resource, the server SHALL apply all database values in one transaction or none.

#### Scenario: One invalid key
- **WHEN** the second key of a patch is invalid
- **THEN** no key changes and the revision does not move

### Requirement: Stale revision

If a patch carries a revision that is not the current revision, then the server SHALL refuse the patch with 412.

#### Scenario: Old revision
- **WHEN** a patch carries an old revision
- **THEN** the server answers 412 with the NEW code settings.revision-stale and changes nothing

### Requirement: Unknown key

If a patch names an undeclared key, then the server SHALL refuse the patch with 400.

#### Scenario: Unknown key
- **WHEN** a patch names a key that no setting declares
- **THEN** the server answers 400 with code settings.key-unknown and changes nothing

### Requirement: Static-only key

If a patch writes a sensitive key that only an environment variable or a file can set, then the server SHALL refuse the patch with 409.

#### Scenario: Sensitive key
- **WHEN** a patch writes the SMTP password
- **THEN** the server answers 409 with code settings.static-only and changes nothing

### Requirement: Locked key

If a patch writes a key that the static layer locks, then the server SHALL refuse the whole patch and name the lock.

#### Scenario: Refuse locked key
- **WHEN** a patch writes a locked key
- **THEN** the server answers 409 that names the lock

### Requirement: Fresh step

When a patch reduces security, the server SHALL require a fresh authentication step before any write.

#### Scenario: Refuse weaker change
- **WHEN** a patch reduces security with no fresh step
- **THEN** the server answers 403 with code mfa.fresh-step-required and changes nothing

#### Scenario: Access token
- **WHEN** a patch reduces security and the caller uses an access token
- **THEN** the server answers 403 with code mfa.fresh-step-required and changes nothing

### Requirement: Refuse a change that leaves no console sign-in path

The server SHALL refuse a change of the installation settings that leaves `signIn.localPassword.enabled` at `"false"` while the installation has no identity provider. The answer SHALL be 400 with the code `local-user.no-sign-in-path`, the server SHALL change nothing and SHALL write an audit entry with the outcome denied. When the server cannot list the identity providers, it SHALL answer 503, change nothing and write an audit entry with the outcome denied. A stored provider SHALL count only while it is enabled. While `signIn.localPassword.enabled` is `"false"`, the server SHALL refuse a disable or a delete of the last enabled identity provider with 409 and the same code, change nothing and write an audit entry with the outcome denied; when it cannot read the providers or the setting, it SHALL answer 503 and change nothing.

#### Scenario: Turn the password sign-in off with no provider
- **WHEN** a caller patches `signIn.localPassword.enabled` to `"false"` and the installation has no identity provider
- **THEN** the server answers 400 with the code `local-user.no-sign-in-path` and the revision does not change

#### Scenario: Turn the password sign-in off with a provider
- **WHEN** a caller patches `signIn.localPassword.enabled` to `"false"` and the installation has an identity provider
- **THEN** the change applies

#### Scenario: Remove the last provider with the password sign-in off
- **WHEN** `signIn.localPassword.enabled` is `"false"` and a caller disables or deletes the last enabled identity provider
- **THEN** the server answers 409 with the code `local-user.no-sign-in-path` and the provider stays enabled

### Requirement: Idempotency key required

If a patch has no Idempotency-Key header, then the server SHALL refuse the patch.

#### Scenario: Missing key
- **WHEN** a patch comes with no Idempotency-Key header
- **THEN** the server refuses the request and changes nothing

### Requirement: Idempotent replay

When a patch repeats an Idempotency-Key with the same body, the server SHALL answer the stored result and write no second change.

#### Scenario: Replay
- **WHEN** a client repeats a patch with the same key and body
- **THEN** the answer is the same and the revision moves once

#### Scenario: Key reuse
- **WHEN** a client repeats the key with another body
- **THEN** the server refuses the request and changes nothing

### Requirement: Audit trail

When a database value changes, the server SHALL write one audit entry for each changed key with the old and the new value.

#### Scenario: Audit entry
- **WHEN** a patch changes one key
- **THEN** one audit entry names the key, the old value, the new value and the principal

#### Scenario: Masked value
- **WHEN** a changed value is sensitive
- **THEN** the audit entry shows a mask in place of the value

### Requirement: Apply the sign-in path rule in the transaction of each write

The server SHALL apply the rule of a sign-in path in the database transaction of each write that can leave `signIn.localPassword.enabled` at `"false"` with no identity provider: a change of the installation settings, and an update that disables, a disable or a delete of a stored identity provider. A refused write SHALL change nothing, and a write that cannot read the providers or the setting SHALL fail closed.

#### Scenario: A settings change and a disable at the same time
- **WHEN** a change of `signIn.localPassword.enabled` to `"false"` and a disable of the last enabled identity provider run at the same time
- **THEN** at most one of them passes, and the other gets `local-user.no-sign-in-path`

#### Scenario: An enabled provider that the server cannot reach
- **WHEN** the only enabled identity provider cannot be reached and a caller sets `signIn.localPassword.enabled` to `"false"`
- **THEN** the change applies, because an enabled provider counts

#### Scenario: The check of the transaction refuses alone
- **WHEN** the check of the handler passes but the transaction finds no enabled identity provider
- **THEN** the change answers with `local-user.no-sign-in-path`, writes a denied audit entry and changes nothing

### Requirement: Refuse a start with the password sign-in off and no identity provider

A server process that runs the api component SHALL NOT start when the static layer sets `signIn.localPassword.enabled` to `"false"`, the configuration sets no identity provider, and the store holds no enabled identity provider. The start error SHALL name the setting and the fix. The server SHALL write an audit entry with the outcome denied when it can, and the refusal SHALL NOT depend on that entry. When the server cannot read the providers, it SHALL NOT start.

#### Scenario: Static false and no provider
- **WHEN** the server starts with a static `"false"` and no identity provider
- **THEN** the start fails with an error that names `signIn.localPassword.enabled`

### Requirement: Refuse a restore that brings back no sign-in path

A restore SHALL refuse, as corrupt, a backup whose restored rows hold `signIn.localPassword.enabled` at `"false"` and no enabled identity provider, when the configuration of the server sets no identity provider and no static value other than `"false"`. The refused restore SHALL change no live data, SHALL store the text of the rule as its error and SHALL write an end entry with the outcome denied and the rule as its reason. Both SQL dialects SHALL apply the rule.

#### Scenario: Restore a backup with no sign-in path
- **WHEN** a restore applies a backup that holds `"false"` and no enabled identity provider
- **THEN** the restore fails, the live data does not change, and the audit log holds a denied entry that names the rule

### Requirement: Grace period of superseded checkpoint blobs

The installation SHALL declare the setting `stack.supersededGraceMinutes`: a whole number of minutes from 60 to 10080, default 60, held by the database layer and applied live. The sweep of superseded checkpoint blobs SHALL delete a marked blob only when its mark is older than the effective value. A change to a shorter period SHALL count as a change that reduces security. The sweep SHALL delete nothing when it cannot read the value or when the value is outside the bounds.

#### Scenario: Read the default
- **WHEN** an administrator reads the installation settings and no layer sets the key
- **THEN** `stack.supersededGraceMinutes` answers 60 with the source default

#### Scenario: Refuse a value outside the bounds
- **WHEN** an administrator patches the key to 59
- **THEN** the server answers 400 `settings.value-invalid` and the value stays

#### Scenario: A longer grace keeps a mark
- **WHEN** the setting is 180 and a mark is 120 minutes old
- **THEN** the sweep keeps the mark and the blob, and deletes them once the mark is older than 180 minutes

#### Scenario: A grace that the sweep cannot read
- **WHEN** the read of the setting fails
- **THEN** the sweep deletes nothing and returns the error

### Requirement: Show how the server finds the client address

When a principal with the read action reads the settings of the installation, the server SHALL answer the trusted proxies, the forwarding header that it reads, and the time and the peer address of the last request with a forwarding header from a peer that is not a trusted proxy. The server SHALL write at most one log warning in an hour for such requests. The server SHALL never show or log the value of the header, and SHALL never trust a peer because of it.

#### Scenario: Forged forwarding header
- **WHEN** a peer that is not a trusted proxy sends requests with a forwarding header
- **THEN** the settings show the peer, the log has one warning, neither holds the value of the header, and the trusted proxies stay the same

### Requirement: Show the limits of the passkey sign-in

When a principal with the read action reads the settings of the installation, the server SHALL answer the effective limits of the passkey sign-in. The answer SHALL be null when the server has no passkeys. A patch SHALL NOT change these values.

#### Scenario: Read the limits
- **WHEN** a principal reads the settings of an installation with passkeys
- **THEN** the answer holds the limits of the starts, the failures, the checks and the used challenges
