## ADDED Requirements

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
