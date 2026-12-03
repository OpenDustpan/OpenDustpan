## ADDED Requirements

### Requirement: Token issue checks cover for a protected group

The server SHALL enforce this rule in the write transaction and SHALL refuse and audit a violation.

#### Scenario: Issuer lacks cover
- **WHEN** a member of a protected group issues a token and the reach does not cover the group reach
- **THEN** the server answers 403 and issues no token

#### Scenario: Issuer has cover
- **WHEN** the reach covers the group reach
- **THEN** the server issues the token
