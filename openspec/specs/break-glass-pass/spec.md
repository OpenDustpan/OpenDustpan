# break-glass-pass Specification

## Purpose
A person whose state write a gate in error refused can get a break-glass pass for that write. The person gives a reason in a console session with a fresh sign-in, and sends the ID of the pass in a header of the next write. The pass works one time, for 15 minutes, for that person, unit and operation kind, and the audit log holds its issue and its use. A pass does not let a write through a gate that denies it or asks for an approval, and it does not repair the gate.

## Requirements

### Requirement: Single use

When a caller presents a valid break-glass pass, the server SHALL mark the pass used in the same transaction as the audit entry of the use.

#### Scenario: Second use
- **WHEN** a caller presents the same pass twice
- **THEN** the server refuses the second request and writes an audit entry

### Requirement: Expiry

If a pass is older than 15 minutes, then the server SHALL refuse the pass.

#### Scenario: Late use
- **WHEN** a caller presents a pass after 15 minutes
- **THEN** the server answers 403 and writes no state

### Requirement: Issue a pass

When a person with the action `namespace:break-gate-error` and a fresh authentication asks for a pass for a decision record, the server SHALL store one pass and its audit entry of the kind `override` in one transaction, and answer 201 with the ID of the pass. The pass SHALL be for that person, the unit of the record and its operation kind. The setting `freshAuthEnabled` SHALL NOT turn off the fresh authentication.

#### Scenario: Issue
- **WHEN** the person whose write a gate in error refused gives a reason in a session with a fresh authentication
- **THEN** the server answers 201 with the pass ID, the record ID, the operation kind and the end time, and the audit entry holds the reason, the pass, the record and each gate in error

#### Scenario: No fresh authentication
- **WHEN** the request has an access token or an old sign-in, with `freshAuthEnabled` on or off
- **THEN** the server answers 403 with `mfa.fresh-step-required`, stores no pass and writes an audit entry

#### Scenario: Not the holder
- **WHEN** another person asks for a pass for the record
- **THEN** the server answers 403, stores no pass and writes an audit entry

#### Scenario: No gate in error
- **WHEN** a deny, an approval requirement or an allow is the result of the record
- **THEN** the server answers 422 and stores no pass

#### Scenario: Unknown record
- **WHEN** the namespace does not hold the record, or its ID is not valid
- **THEN** the server stores no pass and does not say whether another namespace holds the record

### Requirement: No built-in role breaks a gate error

The server SHALL hold `namespace:break-gate-error` and `installation:break-gate-error` in no built-in role.

#### Scenario: Built-in roles
- **WHEN** a caller lists the built-in roles
- **THEN** none holds one of the two actions

### Requirement: Final gate of the installation

If a final gate of the installation is in error, then the server SHALL issue a pass that passes it only to a person who also holds `installation:break-gate-error` on the installation, and SHALL refuse each other pass at the use.

#### Scenario: Issue without the installation action
- **WHEN** a person without `installation:break-gate-error` asks for a pass for such a record
- **THEN** the server answers 403 and writes a denied audit entry for that action on the installation

#### Scenario: Gate becomes final after the issue
- **WHEN** a write names a pass that does not pass a final gate, and a final gate of the installation is in error
- **THEN** the server refuses the write and the pass stays unused

### Requirement: Send a pass in a header

When a state write that a gate checks has the header `X-Dustpan-Break-Glass-Pass`, the server SHALL give its pass ID to the gates. If the header has more than one value or a value that is not a pass ID, then the server SHALL refuse the write with 403 and an audit entry before it evaluates a gate.

#### Scenario: OpenTofu passes a gate in error
- **WHEN** the OpenTofu CLI sends the header of a valid pass at the lock with the setting `headers` of its HTTP backend
- **THEN** the lock and the apply succeed once, and the next apply with the same pass is refused

#### Scenario: Bad header
- **WHEN** the header has two values, an empty value, SQL text or a control character
- **THEN** the server answers 403 in the shape of the tool and stores no state
