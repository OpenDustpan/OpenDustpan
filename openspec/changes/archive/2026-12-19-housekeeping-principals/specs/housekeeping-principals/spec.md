## ADDED Requirements

### Requirement: The remaining sweeps are attributed

The sweep of access tokens, the expiry of temporary administrators and the rotation of issuer keys SHALL authorize their action through the stored grants of their principals, and each audit entry of each run SHALL name that principal.

#### Scenario: Token sweep
- **WHEN** the sweep of access tokens ends an expired token
- **THEN** the audit entry names the housekeeping principal of the token sweep, never `@server`

### Requirement: No grant in code

The server SHALL decide each action of a housekeeping principal only from its stored grants of the roles of its purpose. No rule in code SHALL give an action to a housekeeping principal. The namespace service principal keeps its rule in code until the first trigger change removes it with the run-as principal that replaces it (design decision 3).

#### Scenario: Revoked grant
- **WHEN** the grant of the role `housekeeping-token-sweep` on `@server` is revoked and the token sweep runs
- **THEN** the server denies `server:manage-token-policy` to `housekeeping:token-sweep`, the sweep changes nothing, and the audit log has one entry with the outcome `denied` that names the principal and the action

#### Scenario: Stored grant out of purpose
- **WHEN** a stored grant of the role `site-administrator` on `@server` names `housekeeping:artifact-sweep`
- **THEN** the server denies `server:manage-access` to that principal

### Requirement: No sign-in as a housekeeping principal

The server SHALL refuse each credential that names a built-in housekeeping principal, and SHALL refuse a grant to it of a role that its purpose does not hold.

#### Scenario: Token for a housekeeping principal
- **WHEN** an administrator asks for an access token of a housekeeping principal
- **THEN** the server answers 403 `principal.housekeeping` and makes no token

#### Scenario: Grant out of purpose
- **WHEN** an administrator grants the role `admin` to the artifact sweep principal
- **THEN** the server answers 422 `access.grant-out-of-purpose` with the purpose `artifact-sweep` and stores no grant
