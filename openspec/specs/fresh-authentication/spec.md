# fresh-authentication Specification

## Purpose
A site administrator can require a fresh authentication step for sensitive actions. A change to an authentication factor always requires a fresh step, even when the setting is off.

## Requirements

### Requirement: The fresh step is opt-in

The installation SHALL have the setting `freshAuthEnabled`, a boolean with the effective default `false`. The settings API SHALL show its effective value and source. While it is off, the server SHALL ask a person for no fresh authentication at the steps of the one fresh-authentication window. While it is on, each of those steps SHALL ask for one, as before. If the server cannot read the setting, it SHALL ask for one.

#### Scenario: Default off
- **WHEN** an installation has no value for `freshAuthEnabled`
- **THEN** the settings API shows `false` with its source `default`

#### Scenario: Token approves a destroy with the setting off
- **WHEN** the setting is off and an access token that holds the grant approves a `destroy`
- **THEN** the server accepts the approval and writes the audit entry

#### Scenario: Token is refused with the setting on
- **WHEN** the setting is on and an access token approves a `destroy`
- **THEN** the answer is 403 `mfa.fresh-step-required` and nothing changes

#### Scenario: Setting cannot be read
- **WHEN** the setting store returns an error
- **THEN** the server asks for a fresh step

### Requirement: Turning the setting off is a weaker change

A change of `freshAuthEnabled` from on to off SHALL need a fresh step while it is on. A change from off to on SHALL need none. Each change SHALL write an audit entry with the old and the new value. A server with no console sign-in has no step to ask for, so it SHALL refuse the change from on to off; the static key is the path to off there.

#### Scenario: On to off without a step
- **WHEN** the setting is on and a request with no fresh step turns it off
- **THEN** the answer is 403 `mfa.fresh-step-required` and the setting stays on

#### Scenario: On to off with sign-in wiring and no console
- **WHEN** the setting is on, the server has its console sign-in wiring but serves no console (as `opendustpan dev` does), and a request with an access token turns the setting off
- **THEN** the answer is 403 `mfa.fresh-step-required`, the setting stays on, and the refusal writes an audit entry

#### Scenario: On to off with no sign-in wiring
- **WHEN** the setting is on, the server has no console sign-in (`opendustpan serve` with no OIDC or LDAP provider and no `--public-url` that the sign-in accepts (HTTPS, or HTTP on localhost or a loopback address), or a handler that an embedder of the public SDK builds without sign-in), and a request with an access token that holds the settings grant turns the setting off
- **THEN** the answer is 403 `mfa.fresh-step-required`, the message names `--fresh-auth-enabled`, the setting stays on, and an audit entry records the refusal

#### Scenario: Off to on
- **WHEN** the setting is off and a request with an access token turns it on
- **THEN** the setting is on and an audit entry holds both values

### Requirement: Stored rules show that they are not enforced

While the setting is off, an approval rule with `freshAuthSeconds` and a namespace with `freshAuthForApprovals` SHALL keep their stored values. The rule API and the namespace API SHALL show `"enforced": false` for each of them. The server SHALL write no silent change to a rule.

#### Scenario: Rule with a window, setting off
- **WHEN** an approval rule has `freshAuthSeconds` 300 and the setting is off
- **THEN** the rule API shows 300 with `"enforced": false`

### Requirement: Only a person approves a destroy without a step

With the setting off, the server SHALL accept an approval of a `destroy` with `auth: none` only from a principal of the kind person. The handler, the service and the store SHALL each allow that one kind and refuse every other kind. Each layer SHALL refuse alone, with no help from the other layers.

#### Scenario: A service principal cannot approve a destroy with the setting off
- **WHEN** the setting is off and a service principal that holds `job:approve` approves a `destroy`
- **THEN** the approval is refused and nothing changes

#### Scenario: A workload principal cannot approve a destroy with the setting off
- **WHEN** the setting is off and a workload principal that holds `job:approve` (a job token or a trust-rule token) approves a `destroy`
- **THEN** the approval is refused and nothing changes

#### Scenario: An agent principal cannot approve a destroy with the setting off
- **WHEN** the setting is off and an agent principal approves a `destroy`
- **THEN** the approval is refused and nothing changes

#### Scenario: A person with an access token approves a destroy with the setting off
- **WHEN** the setting is off and a person's access token that holds `job:approve` approves a `destroy`
- **THEN** the approval is accepted with `auth: none` and the audit entry is written

### Requirement: A confirmation recorded with no step stops counting when the setting is on

The confirmation gate SHALL read the setting when it evaluates the approvals. A confirmation that records `auth: none` SHALL count only while the setting is off. While the setting is on, it SHALL NOT count, also when the server recorded it with the setting off, and the gate SHALL need a valid fresh authentication.

#### Scenario: Setting turned on after a confirmation with no step
- **WHEN** a confirmation was recorded with `auth: none` while the setting was off, and the setting is now on
- **THEN** the confirmation gate stays waiting and the job does not start its phase

#### Scenario: Confirmation with no step and the setting off
- **WHEN** the setting is off and the starter's confirmation records `auth: none`
- **THEN** the confirmation gate opens

### Requirement: Steps that stay

The first-administrator code, the issue of an enrollment code and the proof of a break-glass pass SHALL NOT depend on the setting.

#### Scenario: First-administrator code with the setting off
- **WHEN** the setting is off and a person uses the first-administrator code
- **THEN** the server asks for the code as before

### Requirement: A factor change needs a fresh step whatever the setting says

The change or reset of a factor (a passkey begin, finish or removal, and the reset of a local user) SHALL need a fresh step whatever the setting says. The route handler SHALL check it, and `internal/mfasvc` SHALL check it again in each of its begin, finish and remove methods. Each check SHALL refuse alone, with no help from the other.

#### Scenario: Passkey removal with the setting off and no fresh step
- **WHEN** the setting is off and a caller with an access token or a stale session removes a passkey
- **THEN** the handler refuses with 403 `mfa.fresh-step-required`

#### Scenario: Service called with no fresh step
- **WHEN** a caller reaches the `internal/mfasvc` remove or register method with an `Actor` that has no fresh step, and the setting is off
- **THEN** the service refuses and writes a refusal audit entry

#### Scenario: Finish of a registration with no fresh step
- **WHEN** a caller reaches the `internal/mfasvc` finish-registration method with an `Actor` that has no fresh step, and the setting is off
- **THEN** the service refuses with `mfa.ErrFreshStep` and writes a refusal audit entry

#### Scenario: Local-user reset with the setting off and no fresh step
- **WHEN** the setting is off and a caller with no fresh step resets a local user
- **THEN** the server refuses with 403 `mfa.fresh-step-required`

### Requirement: The session policy names the window freshAuthSeconds

The session policy API SHALL show and change the one fresh-authentication window with the field `freshAuthSeconds`, and SHALL show with `freshAuthDefault` whether the server default applies. The audit entry of a change SHALL use the change key `freshAuthSeconds`. The API SHALL refuse the field `tokenFreshnessSeconds` as an unknown field.

#### Scenario: Default window
- **WHEN** no administrator set the window
- **THEN** `GET /api/server/session-policy` answers `freshAuthSeconds` 900 and `freshAuthDefault` true

#### Scenario: Change of the window
- **WHEN** an administrator sends `PATCH /api/server/session-policy` with `{"freshAuthSeconds":0}`
- **THEN** the answer has `freshAuthSeconds` 0 and `freshAuthDefault` false, and the audit entry has one change of `freshAuthSeconds` to 0

#### Scenario: Old field name
- **WHEN** a request sends `PATCH /api/server/session-policy` with `{"tokenFreshnessSeconds":60}`
- **THEN** the answer is 400 and the policy does not change

### Requirement: The fresh step reads the sealed fact of the sign-in

When a change needs a fresh step, the installation API SHALL read the fresh fact of the access cookie of the session, and SHALL NOT read the time of the sign-in alone. A missing, forged, expired or foreign access cookie SHALL give no fresh step.

#### Scenario: Forged, expired or foreign access cookie
- **WHEN** the access cookie is forged, changed, expired, missing, or belongs to another session or another person
- **THEN** the server gives no fresh step, even when the sign-in time is recent

### Requirement: The kind of the fact counts only for its sign-in method

A passkey, or a password and a second factor, SHALL count for each method. A new authentication at the identity provider SHALL count for OpenID Connect, SAML and CAS only. A password alone, local or LDAP, SHALL count only for a person with no factor, in an installation with no SSO provider, while `mfa.requireForAll` is off. A plain OAuth 2.0 provider and the trusted header SHALL give no fresh step.

#### Scenario: Password alone of a person with a passkey
- **WHEN** a person with a passkey signed in with a password alone and sends a change that needs a fresh step
- **THEN** the server answers 403 with `mfa.fresh-step-required` and the `reauthenticate` path `/api/dustpan/v1/sign-in/passkey/begin`

#### Scenario: Password alone of a person with no factor and no SSO provider
- **WHEN** a person with no factor signed in with a password in an installation with no SSO provider and sends the change in the window
- **THEN** the server accepts the change

#### Scenario: Plain OAuth 2.0 with no factor
- **WHEN** a person who signed in through a plain OAuth 2.0 provider and has no factor sends the change
- **THEN** the server answers 403 with `mfa.fresh-step-required` and a message that names the route that enrolls a passkey

#### Scenario: Trusted header
- **WHEN** a person who signed in through the trusted header sends the change, whatever the access cookie claims
- **THEN** the server gives no fresh step from the sign-in

### Requirement: Only a person of a known provider gets a fresh step

An agent, a service and a workload SHALL never get a fresh step. A session of a provider that the server does not know SHALL get no fresh step.

#### Scenario: Agent
- **WHEN** the owner of the session is an agent, a service or a workload, with a recent passkey fact
- **THEN** the server gives no fresh step

#### Scenario: Setting off
- **WHEN** `freshAuthEnabled` is off
- **THEN** a change of the one fresh-authentication window asks for no fresh step, as before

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

#### Scenario: Delete under a lock to on
- **WHEN** the static layer locks the setting on, the database value is `true`, the server has no console sign-in, and a request with an access token deletes the database value
- **THEN** the answer is 403 `mfa.fresh-step-required` and the database value stays
