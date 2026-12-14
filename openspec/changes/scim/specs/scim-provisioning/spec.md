## ADDED Requirements

### Requirement: scim-auth

If a SCIM request has no SCIM-scoped credential, then the server SHALL answer 401 and write no row.

#### Scenario: Wrong token
- **WHEN** a create arrives with a wrong token
- **THEN** the server answers 401, writes no row and writes an audit entry.

### Requirement: provision

When a SCIM client sends a valid create, the server SHALL store the user, the group and the membership with stable IDs.

#### Scenario: Create and use
- **WHEN** a client creates a user and a group and adds the user
- **THEN** the user runs the Pulumi CLI and OpenTofu through the group grant.

### Requirement: scim-source

When SCIM creates a person, the server SHALL store the person with the source scim.

#### Scenario: Source
- **WHEN** SCIM creates a person
- **THEN** the person has the source scim and the same subject on each update.

### Requirement: scim-input-containment

If a SCIM filter, path value or body field has a character outside the allowlist, then the server SHALL refuse the request with 400 and pass no raw value to the store.

#### Scenario: Hostile filter
- **WHEN** a filter holds a quote, a control character or a line break
- **THEN** the server answers 400, runs no query with that value and writes an audit entry.

### Requirement: protected-group

If a SCIM membership targets a protected group that does not trust the identity provider, then the server SHALL refuse the add with 403.

#### Scenario: Protected
- **WHEN** a membership targets such a group
- **THEN** the server answers 403 and writes an audit entry.

### Requirement: duplicate

If a SCIM create repeats a stored subject, then the server SHALL answer 409.

#### Scenario: Duplicate
- **WHEN** a create repeats a subject
- **THEN** the server answers 409 and keeps the stored user.

### Requirement: disable-on-removal

When a SCIM client deletes a user, the server SHALL disable the sessions and the access tokens of the user and keep them.

#### Scenario: Delete
- **WHEN** a client deletes a user
- **THEN** the person is disabled, the session generation grows by 1, the rows stay and the next CLI command gives 401.

### Requirement: opt-in-revocation

Where the revocation setting is on, the server SHALL revoke the access tokens of a removed user.

#### Scenario: Revoke
- **WHEN** the setting is on and a client deletes a user
- **THEN** the tokens are revoked and each revocation has an audit entry.

### Requirement: break-glass-guard

If a SCIM removal targets the last enabled break-glass principal, then the server SHALL answer 409 with no disable.

#### Scenario: Last one
- **WHEN** a DELETE targets that principal
- **THEN** the server answers 409 and changes no session or token.

### Requirement: rate-limit

If a SCIM credential sends DELETEs above the removal limit, then the server SHALL answer 429 for the excess.

#### Scenario: Burst
- **WHEN** a credential sends 101 DELETEs in 5 minutes
- **THEN** the server answers 429 for the excess and keeps those users enabled.

### Requirement: audit

The server SHALL write an audit entry for each SCIM write, disable and revocation in the same transaction as the change.

#### Scenario: Entries
- **WHEN** SCIM writes and removals happen
- **THEN** the audit export lists each entry with actor and time.

### Requirement: scim-error-mapping

If the one membership function refuses a SCIM add, then the server SHALL answer a SCIM error. (Moved from one-membership-function-identity-provider.)

#### Scenario: SCIM error
- **WHEN** the function refuses a SCIM add
- **THEN** the server answers a SCIM error with code access.denied that names the group and the rule.

#### Scenario: Audit failure on refused add
- **WHEN** the audit write for a refused SCIM add fails
- **THEN** the server answers 500 and adds no membership.

### Requirement: atomic-patch

If one operation of a SCIM PATCH request is refused, then the server SHALL refuse the whole request and commit no operation. (Moved from one-membership-function-identity-provider.)

#### Scenario: Atomic SCIM patch
- **WHEN** one operation of a SCIM PATCH is refused and another is accepted
- **THEN** the server refuses the whole request and commits no row.

### Requirement: bulk-status

When a SCIM Bulk request holds several operations, the server SHALL answer a status for each operation. (Moved from one-membership-function-identity-provider.)

#### Scenario: Mixed bulk
- **WHEN** one operation of a SCIM Bulk request is refused and another is accepted
- **THEN** the server commits the accepted operation, and the answer gives the refusal status for the refused operation and the success status for the other.

### Requirement: credential-gate

When a caller creates, rotates or revokes a SCIM credential, the server SHALL require server:manage-sign-in on the installation and a fresh authentication inside the one window. (Moved from one-membership-function-identity-provider.)

#### Scenario: Missing action
- **WHEN** a caller without server:manage-sign-in changes a SCIM credential
- **THEN** the server answers 403.

#### Scenario: Missing fresh step
- **WHEN** a caller with the action has no fresh authentication inside the one window
- **THEN** the server answers 403 with code mfa.fresh-step-required.

#### Scenario: No factor
- **WHEN** a caller with the action has enrolled no factor
- **THEN** the server answers 403 with a message that names the enrollment page and each way to enroll.

### Requirement: credential-alert

When a SCIM credential changes, the server SHALL write an audit entry and a WARN line with the injected logger, and SHALL fail the change with no state change when the audit write fails. (Moved from one-membership-function-identity-provider.)

#### Scenario: Alert on change
- **WHEN** a SCIM credential is created, rotated or revoked
- **THEN** the server writes one audit entry and one WARN line.

#### Scenario: Failed audit ends change
- **WHEN** the audit write fails
- **THEN** the server answers 500 and changes no credential.

### Requirement: credential-expiry-alert

When a SCIM credential is within 168 hours of its expiry, the server SHALL write one audit entry and one WARN line for that credential and expiry value. (Moved from one-membership-function-identity-provider.)

#### Scenario: Expiry warning
- **WHEN** a credential nears expiry
- **THEN** one alert is written for each credential and expiry value, also after a restart.

#### Scenario: Expired credential flood
- **WHEN** a client uses an expired credential 1000 times in one minute
- **THEN** the server refuses each use and writes one audit entry for that credential and expiry value.
