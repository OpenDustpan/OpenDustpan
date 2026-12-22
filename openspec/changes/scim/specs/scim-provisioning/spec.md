## ADDED Requirements

### Requirement: A connection holds the right of an identity provider to write

The server SHALL make a SCIM connection, its service principal, a grant of the role `scim-provisioner` on the connection, its first token, the audit entry and the alert in one transaction. A caller SHALL need `server:manage-sign-in`, and a fresh authentication when `freshAuthEnabled` is on.

#### Scenario: New connection
- **WHEN** a site administrator makes a connection for an existing sign-in provider
- **THEN** the answer is 201 with the base URL and the token, and the grant names the administrator as its creator

#### Scenario: Failed audit entry
- **WHEN** the write of the audit entry fails
- **THEN** the answer is 500 and there is no connection, principal, grant or token

#### Scenario: Caller without the action
- **WHEN** a caller without `server:manage-sign-in` makes or changes a connection
- **THEN** the answer is 403

#### Scenario: Fresh step
- **WHEN** `freshAuthEnabled` is on and the caller has no fresh authentication
- **THEN** the answer is 403 with the code `mfa.fresh-step-required`

#### Scenario: Provider in use
- **WHEN** a person deletes a sign-in provider that a connection names
- **THEN** the answer is 409 and names the connection

### Requirement: A SCIM token works on one connection only

The server SHALL accept on the SCIM routes only a live token of the kind `scim` of the connection in the path, whose principal holds the action of the route. No other route SHALL accept the kind. The IP allowlists SHALL apply.

#### Scenario: Wrong credential
- **WHEN** a request has no token, an expired token, a token of another kind or a token of another connection
- **THEN** the answer is 401 in the SCIM error form, nothing changes and the audit log has an entry

#### Scenario: Token on another API
- **WHEN** a SCIM token calls a route outside its connection
- **THEN** the answer is 401

#### Scenario: Revoked grant
- **WHEN** an administrator revoked the grant of the connection
- **THEN** the answer is 403

### Requirement: Tokens change with no gap

A connection SHALL have at most two live tokens. A token SHALL live at most 365 days. The server SHALL store its hash and SHALL show its value once.

#### Scenario: Third token
- **WHEN** a person makes a token and two live tokens exist
- **THEN** the answer is 409

#### Scenario: Life that is too long
- **WHEN** a person asks for a token of 366 days
- **THEN** the answer is 400

### Requirement: A token warns before it expires

The server SHALL warn 14 days and 3 days before the expiry of a SCIM token, with the settings of the warnings of access tokens. It SHALL send each warning once.

#### Scenario: Restart
- **WHEN** the server restarts after a warning
- **THEN** it does not send the same warning again

### Requirement: A user is paired by the subject of the sign-in provider

The server SHALL pair a SCIM user with the principal whose subject is the ID of the paired provider, a colon and the `externalId`. It SHALL never pair by `userName` or an email. When no such principal exists, it SHALL make a person with the source `scim`, no grant and no group.

#### Scenario: Person who signs in later
- **WHEN** SCIM makes a user, and the person signs in through the paired provider with the same subject
- **THEN** there is one principal

#### Scenario: Person who signed in before
- **WHEN** SCIM makes a user for a principal that exists
- **THEN** the user is linked to the principal, and its source, grants and groups do not change

#### Scenario: User name of an administrator
- **WHEN** SCIM makes a user with the `userName` of an administrator and another `externalId`
- **THEN** the server makes another person, and the administrator does not change

#### Scenario: Repeated user
- **WHEN** a create repeats an `externalId` or a `userName` of the connection
- **THEN** the answer is 409 `uniqueness`

#### Scenario: Changed external ID
- **WHEN** a request changes the `externalId` of a user
- **THEN** the answer is 400 `mutability`

### Requirement: SCIM writes only to ordinary persons

The server SHALL refuse a SCIM write to a principal that is not a person, a break-glass account, a temporary administrator, a dev person, a local user or a reserved subject. It SHALL refuse a change of `userName` or `emails` of a member of a protected group. Each refusal SHALL have an audit entry.

#### Scenario: Break-glass account
- **WHEN** SCIM deactivates a break-glass account, also when another one works
- **THEN** the answer is 403 and the account does not change

#### Scenario: Attribute of a protected member
- **WHEN** SCIM changes the `userName` of a member of a protected group
- **THEN** the answer is 403 and the user does not change

### Requirement: A termination applies at once

On `active: false` or `DELETE`, the server SHALL disable the person, end the console sessions, end the memberships of the connection and write the audit entry in one transaction. It SHALL keep the access tokens, and they SHALL not work. No count of terminations SHALL refuse one.

#### Scenario: Next command
- **WHEN** SCIM terminates a person
- **THEN** the next CLI command with a token of the person gets 401

#### Scenario: Many terminations
- **WHEN** SCIM terminates 200 persons and sends each request that got 429 again
- **THEN** all 200 are disabled

#### Scenario: Deleted user
- **WHEN** SCIM reads a user after its `DELETE`
- **THEN** the answer is 404, and the audit log still names the person

### Requirement: Revocation of the tokens is opt-in

The setting `identity.revokeTokensOnRemoval` SHALL be off by default, and the API SHALL show its effective value. When it is on, a termination SHALL revoke the access tokens in the same transaction, with an audit entry for each.

#### Scenario: Setting on
- **WHEN** the setting is on and SCIM terminates a person
- **THEN** the tokens are revoked, and an enable does not bring them back

### Requirement: Only the connection that disabled a person enables the person

The server SHALL enable a person on `active: true` only when the same connection disabled the person.

#### Scenario: Return of a person
- **WHEN** a connection disabled a person and sends `active: true`
- **THEN** the person is enabled

#### Scenario: Disabled by an administrator
- **WHEN** an administrator disabled the person, before or after a termination
- **THEN** the answer to `active: true` is 403, the person stays disabled and the audit log has an entry

### Requirement: A SCIM group gives rights only through a mapping

The server SHALL store a SCIM group with an ID of its own. No grant SHALL name it. A stored mapping SHALL name the connection, that ID and a group. The rules of protected groups, closed groups, trust, full sync, suspension and pins SHALL be the same as for a group claim at a sign-in.

#### Scenario: Group with the name of an administrator group
- **WHEN** SCIM makes a group whose `displayName` is the name of a group that exists
- **THEN** its members get no right

#### Scenario: Renamed group
- **WHEN** SCIM changes the `displayName` of a mapped group
- **THEN** the mapping and the memberships stay

#### Scenario: New mapping
- **WHEN** a person maps a SCIM group that has members
- **THEN** the members join the group at once

#### Scenario: Protected group
- **WHEN** SCIM adds a member to a SCIM group that maps to a protected group without trust
- **THEN** SCIM stores the member, the person does not join the group, and the audit entry names the group and the rule

#### Scenario: Removal from a protected group
- **WHEN** SCIM removes a member from a SCIM group that maps to a protected group
- **THEN** the membership loses its rights at once and is suspended for 30 days

#### Scenario: Many removals
- **WHEN** the removals of one connection reach the limit of the removal alert
- **THEN** the server raises the alert and applies each removal

### Requirement: A PATCH is atomic

The server SHALL apply all operations of a `PATCH`, or none.

#### Scenario: One refused operation
- **WHEN** one operation of a `PATCH` is refused
- **THEN** the answer is the SCIM error of that operation and nothing changes

### Requirement: The server accepts a small part of SCIM

The server SHALL accept filters of `eq` on `userName`, `externalId` and `displayName`, joined with `and`. It SHALL ignore the read-only attributes and SHALL refuse each other attribute that it does not keep. It SHALL accept operation names in any case and `active` as a boolean or as the text of one. `/ServiceProviderConfig` SHALL say what is not supported.

#### Scenario: Hostile filter
- **WHEN** a filter holds a quote inside a value, a line feed, `or` or another operator
- **THEN** the answer is 400 `invalidFilter`, and no query runs with the text

#### Scenario: Unknown attribute
- **WHEN** a body holds an attribute that the server does not keep
- **THEN** the answer is 400 `invalidValue` and names the attribute

#### Scenario: Text for active
- **WHEN** a `PATCH` sets `active` to the text `"False"`
- **THEN** the server terminates the person

#### Scenario: Limits
- **WHEN** a body is larger than 1 MiB, or one request has more than 1000 members
- **THEN** the answer is 413, and nothing changes

### Requirement: Each SCIM change has a record

The server SHALL write an audit entry in the transaction of each SCIM change. The entry SHALL name the service principal of the connection, the token ID, the object and the change. It SHALL not hold the token.

#### Scenario: Audit export
- **WHEN** SCIM makes, changes and terminates a person
- **THEN** the audit export lists each change with its actor and time
