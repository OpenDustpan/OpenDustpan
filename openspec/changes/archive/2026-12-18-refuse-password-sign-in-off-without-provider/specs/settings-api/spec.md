## ADDED Requirements

### Requirement: Refuse a change that leaves no console sign-in path

The server SHALL refuse a change of the installation settings that leaves `signIn.localPassword.enabled` at `"false"` while the installation has no identity provider. The answer SHALL be 400 with the code `local-user.no-sign-in-path`, the server SHALL change nothing and SHALL write an audit entry with the outcome denied. When the server cannot list the identity providers, it SHALL answer 503 and change nothing.

#### Scenario: Turn the password sign-in off with no provider
- **WHEN** a caller patches `signIn.localPassword.enabled` to `"false"` and the installation has no identity provider
- **THEN** the server answers 400 with the code `local-user.no-sign-in-path` and the revision does not change

#### Scenario: Turn the password sign-in off with a provider
- **WHEN** a caller patches `signIn.localPassword.enabled` to `"false"` and the installation has an identity provider
- **THEN** the change applies
