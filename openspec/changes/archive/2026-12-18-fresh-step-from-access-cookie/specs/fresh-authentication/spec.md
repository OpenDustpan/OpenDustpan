## ADDED Requirements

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
