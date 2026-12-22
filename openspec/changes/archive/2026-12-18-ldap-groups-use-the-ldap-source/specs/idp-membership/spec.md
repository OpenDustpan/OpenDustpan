## ADDED Requirements

### Requirement: The source of a membership from a sign-in

The server SHALL apply the group values of an LDAP sign-in with the membership source `ldap`, and the group values of each other sign-in method with the source `claim`. The server SHALL change no membership for a provider whose method kind has no source.

#### Scenario: LDAP sign-in
- **WHEN** a person signs in through an LDAP provider that returns groups
- **THEN** the memberships change with the source `ldap` and the provider ID, and the removals count with the kind `identity-provider` and the provider ID

#### Scenario: A kind with no source
- **WHEN** the group values of a provider with a local method kind reach the apply step
- **THEN** no membership changes and the sign-in fails
