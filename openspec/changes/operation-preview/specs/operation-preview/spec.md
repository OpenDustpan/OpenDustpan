## ADDED Requirements

### Requirement: Trusted by default

The system SHALL use the protected image and show the pending change.

#### Scenario: Trusted by default

- **WHEN** a branch edits its image and an independent path gate passes
- **THEN** the system must use the protected image and show the pending change

#### Scenario: Trusted by default refused

- **WHEN** a branch edits its image and the protected image is outside the platform limits of the pool
- **THEN** the system must refuse the preview, never run the proposed image in its place and write an audit entry with the outcome denied

### Requirement: Explicit choice

The system SHALL run only the trusted choice and require distinct consent for the proposed image.

#### Scenario: Explicit choice

- **WHEN** the reviewer approves trusted settings for a sensitive change
- **THEN** the system must run only the trusted choice and require distinct consent for the proposed image

#### Scenario: Trusted approval reused on a retry

- **WHEN** a retry presents an approval of the trusted choice for the proposed choice
- **THEN** the system must refuse the proposed choice, keep the approved selection and write an audit entry with the outcome denied

### Requirement: Proposed settings

The system SHALL run that image for this preview only.

#### Scenario: Proposed settings

- **WHEN** an eligible independent reviewer approves the exact proposed image and all other gates pass
- **THEN** the system must run that image for this preview only

#### Scenario: Proposed settings refused

- **WHEN** the approver of the proposed image is not an eligible independent reviewer
- **THEN** the system must not run the proposed image and write an audit entry with the outcome denied

### Requirement: Solo operator

The system SHALL use permitted proposed settings without prompting or recording a fictitious approval.

#### Scenario: Solo operator

- **WHEN** an administrator selects automatic and no other gate holds
- **THEN** the system must use permitted proposed settings without prompting or recording a fictitious approval

#### Scenario: Fork or author without a grant in automatic mode

- **WHEN** the unit is in automatic mode and the source is a fork, or a pusher of the head has no stored grant on the unit
- **THEN** the system must not use automatic mode, wait as in approval mode and write an audit entry with the reason

### Requirement: Mode is a stored unit setting

The system SHALL read the mode only from the stored unit settings, set through the named action, with who set it, when, and an audit entry on each change.

#### Scenario: Mode changed through the named action

- **WHEN** a principal with `unit:manage` sets the mode of the unit
- **THEN** the system must store the mode with the principal and the time, write an audit entry and show the effective mode and its origin in the API

#### Scenario: Mode set without the action

- **WHEN** a principal without `unit:manage` sets automatic mode
- **THEN** the system must refuse the change with 403 and write an audit entry with the outcome denied

#### Scenario: Branch sets the mode or the selector

- **WHEN** a file of the branch sets the mode or a settings selector
- **THEN** the system must refuse the file, keep the stored values and write an audit entry with the outcome denied

#### Scenario: Unknown mode or missing input

- **WHEN** the stored mode is unknown, a reference does not resolve or an independent result is missing
- **THEN** the system must deny the preview and write an audit entry with the outcome denied

### Requirement: Independent restrictions

The system SHALL withhold dispatch until all requirements pass and refuse any forbidden pool.

#### Scenario: Independent restrictions

- **WHEN** automatic mode encounters an outstanding path approval or a forbidden pool
- **THEN** the system must withhold dispatch until all requirements pass, refuse any forbidden pool and write an audit entry with the outcome denied for the refusal

#### Scenario: Proposed pool, identity or network

- **WHEN** a proposed revision names another pool, another identity or a wider network access in any mode
- **THEN** the system must refuse the preview, write an audit entry with the outcome denied and not use the trusted value as a silent replacement

### Requirement: Ambient identity

The system SHALL give a preview of an untrusted ref only an identity that carries the equivalent of "allowed for untrusted previews", or no identity.

#### Scenario: Unflagged identity

- **WHEN** a preview of an untrusted ref would run with an identity that lacks the flag, or with no service account named
- **THEN** the system must run it with no identity or refuse it, never fall back to the default service account of the pool, and write an audit entry with the outcome denied

### Requirement: Queued change

The system SHALL invalidate prior consent and withhold the grant.

#### Scenario: Queued change

- **WHEN** the head, identity, commands or resolved image changes before dispatch
- **THEN** the system must invalidate prior consent, withhold the grant and write an audit entry with the outcome denied

#### Scenario: Flag removed before dispatch

- **WHEN** the flag "allowed for untrusted previews" of the identity or of an entry is removed between the decision and the dispatch
- **THEN** the system must refuse the dispatch at the recheck and write an audit entry with the outcome denied

### Requirement: Unchanged authority

The system SHALL preserve consent only for a change that the server can compare, and SHALL void consent on each change of a static secret value.

#### Scenario: Unchanged authority

- **WHEN** only a description changes, or a change that the server can compare keeps the same role of a login block
- **THEN** the system must preserve consent after policy reevaluation and record the new provenance

#### Scenario: Static secret value changed

- **WHEN** the value of a static secret in the context changes after consent
- **THEN** the system must void consent, wait for a new decision and write an audit entry with the reason

### Requirement: Credential limits

The system SHALL ignore proposed rules and withhold write credentials in every mode.

#### Scenario: Credential limits

- **WHEN** a proposed file changes rules or requests write credentials
- **THEN** the system must ignore proposed rules, withhold write credentials in every mode and write an audit entry with the outcome denied

#### Scenario: Proposed command of another phase kind

- **WHEN** a proposed command runs `run --all apply -auto-approve`, `state rm` or `force-unlock` in a preview
- **THEN** the backend must refuse each state write, force unlock and state operation of that token, allow only the lock of its own plan and write an audit entry with the outcome denied

### Requirement: Proposed file that is not valid

The system SHALL refuse a proposed settings file that the checks of `operation-settings` do not accept.

#### Scenario: Proposed file with another field

- **WHEN** a proposed file has a field other than the image, the commands and the timeouts, is above the size limit or is a symbolic link
- **THEN** the system must refuse the preview, not use a trusted value as a silent replacement and write an audit entry with the outcome denied
