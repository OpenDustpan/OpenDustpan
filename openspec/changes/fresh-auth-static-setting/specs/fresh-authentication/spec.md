## ADDED Requirements

### Requirement: A static key sets freshAuthEnabled
The server SHALL accept the flag `--fresh-auth-enabled`, the environment variable `DUSTPAN_FRESH_AUTH_ENABLED` and the configuration file key `freshAuthEnabled` as a boolean lock of the setting `freshAuthEnabled`. The settings API SHALL show the locked value with `locked: true` and its source. A start with the key SHALL need no fresh step.

#### Scenario: Lock off with no console
- **WHEN** the server starts with `--fresh-auth-enabled=false` and serves no console
- **THEN** `GET /api/dustpan/v1/settings` shows `freshAuthEnabled` as `false` with `locked: true` and `source` `flag`

#### Scenario: A PATCH of a locked key
- **WHEN** the static layer sets `freshAuthEnabled` and a request sends `PATCH /api/dustpan/v1/settings` with `freshAuthEnabled`
- **THEN** the answer is the locked error that names the source and `--fresh-auth-enabled`, and the value does not change

#### Scenario: A value that is not a boolean
- **WHEN** the server starts with `DUSTPAN_FRESH_AUTH_ENABLED=maybe`
- **THEN** the server does not start, and the error names `DUSTPAN_FRESH_AUTH_ENABLED`

### Requirement: Turning the setting off with no console sign-in is refused
A server with no console sign-in SHALL refuse a change of `freshAuthEnabled` from on to off with 403 `mfa.fresh-step-required`, SHALL write the refusal to the audit log, and SHALL name the static key in the message. The setting service SHALL refuse the same change when no fresh proof is present, also when the handler does not check.

#### Scenario: On to off on serve with no console sign-in
- **WHEN** the setting is on in the database, `opendustpan serve` runs with no OIDC or LDAP provider and no `--public-url` that the sign-in accepts (HTTPS, or HTTP on localhost or a loopback address), and a request with an access token that holds the settings grant turns the setting off
- **THEN** the answer is 403 `mfa.fresh-step-required`, the message names `--fresh-auth-enabled`, the setting stays on, and an audit entry records the refusal

#### Scenario: Off to on with no console sign-in
- **WHEN** the setting is off, the server has no console sign-in, and a request turns the setting on
- **THEN** the change needs no step, and an audit entry holds both values
