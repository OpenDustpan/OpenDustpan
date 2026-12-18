## ADDED Requirements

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
