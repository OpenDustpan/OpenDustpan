# break-glass-pass Specification

## Purpose
Lets one named person write state one time through a gate in error, with an audit entry of who did it and why.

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

### Requirement: Issue a pass to the person of the refused write

When a person asks for a pass with `POST /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}/break-glass` and a reason, the server SHALL issue one pass for the person, the unit and the operation kind of the decision record. The server SHALL store the pass and an audit entry of the kind `override` in one transaction. The entry SHALL name the reason, the pass, the record, the operation kind and each gate in error, and each of them that nobody evaluated.

#### Scenario: Pass for an own refused write
- **WHEN** the person of a state write that gates in error refused asks with a console session, a fresh sign-in, a reason and the action `namespace:break-gate-error`
- **THEN** the server answers 201 with the pass and its expiry

#### Scenario: Record of another person
- **WHEN** the record does not exist, is of another namespace, is not the record of a state write or names another person
- **THEN** the server answers 404 with `gate.not-found` and issues no pass

#### Scenario: Write that a gate denied
- **WHEN** gates in error are not the only reason of the refusal, for example a gate denied the write, a gate needs an approval, a message did not render or the server did not trust the answer of the engine
- **THEN** the server answers 409 with `gate.not-in-error` and issues no pass

#### Scenario: No console session
- **WHEN** an access token, an agent or a service asks for a pass
- **THEN** the server answers 403 with `mfa.fresh-step-required`, issues no pass and writes a denied audit entry

#### Scenario: Old sign-in
- **WHEN** the sign-in of the console session is older than the fresh authentication window, whatever the setting `freshAuthEnabled` says
- **THEN** the server answers 401 with `mfa.fresh-step-required` and the path that starts a new sign-in

#### Scenario: The engine did not answer
- **WHEN** the engine did not answer, and no deny, approval or missing state fact stopped the write
- **THEN** the server answers 201 with a pass whose `unansweredGates` is `true`

### Requirement: No built-in role breaks a gate in error

The server SHALL hold `namespace:break-gate-error` and `installation:break-gate-error` in no built-in role. A caller without `namespace:break-gate-error` on the namespace SHALL get 403.

#### Scenario: Site administrator with no custom role
- **WHEN** a site administrator with no custom role asks for a pass
- **THEN** the server answers 403 and names the missing action

### Requirement: A final gate of the installation needs its own action

If a final gate of the installation is in error, then the server SHALL refuse a pass without `installation:break-gate-error` at the issue and at the use.

#### Scenario: Issue without the action
- **WHEN** a final gate of the installation is in error and the caller holds only `namespace:break-gate-error`
- **THEN** the server answers 403 and names `installation:break-gate-error`

#### Scenario: Final gate at the use
- **WHEN** a pass that is not for final gates meets a final gate of the installation in error
- **THEN** the server refuses the write and the pass stays unused

### Requirement: The write names the pass in a header

When a state write of the OpenTofu HTTP backend, the TFE-compatible API or the Pulumi Cloud-compatible API carries the header `X-Dustpan-Break-Glass-Pass`, the server SHALL give its value to the check of the gates. If the header has more than one value, then the server SHALL refuse the write.

#### Scenario: Real OpenTofu CLI
- **WHEN** the `http` backend sends the ID of a pass with its `headers` setting
- **THEN** `tofu apply` goes on one time, and the next apply with the same pass is refused

#### Scenario: Two values
- **WHEN** the header is in the request two times
- **THEN** the server refuses the write and uses no pass

### Requirement: The use checks the grant again

When a state write uses a pass, the server SHALL check that the caller holds `namespace:break-gate-error` on the namespace at that time, and `installation:break-gate-error` when a final gate of the installation is in error.

#### Scenario: Grant removed after the issue
- **WHEN** an administrator removes the role of the person and the person then writes with the open pass
- **THEN** the server refuses the write, the pass stays unused, and the audit entry says that the pass was refused
