# state-write-break-glass Specification

## Purpose
A gate in error in enforce mode refuses every write of its scope until a person saves the gate again. This capability defines a narrow, audited break-glass for that case. A valid pass for the same holder, unit and operation kind permits one write within 15 minutes. A replayed, expired, mismatched or badly reasoned pass refuses the write, and an error in the change fails closed. The capability break-glass-pass defines how a person gets a pass.

## Requirements

### Requirement: Pass a gate in error once

When a write evaluation ends in error in enforce mode and a valid stored pass matches the holder, the namespace, the unit stable ID and the operation kind, the server SHALL permit the write once within 15 minutes. The store SHALL mark the pass used, store the decision record and append the audit entry of the use in one transaction.

#### Scenario: Error pass
- **WHEN** a gate in enforce mode errors and a valid unused pass matches
- **THEN** the decision permits the write and marks the pass used

#### Scenario: Passed break-glass is a warning
- **WHEN** a valid pass lets a write through a gate in error
- **THEN** the decision result is warn, the record names the pass ID, each gate in error names the pass in BrokenBy, and the gate error stays in the unit results of the record

#### Scenario: Replay
- **WHEN** the same pass is used a second time
- **THEN** the decision refuses the write and the refused record names no pass

#### Scenario: Expired
- **WHEN** the pass is older than 15 minutes
- **THEN** the decision refuses the write

#### Scenario: Other unit or kind
- **WHEN** the pass is used on another unit, operation kind, holder or namespace
- **THEN** the decision refuses the write and consumes no pass

#### Scenario: Failed record rolls the use back
- **WHEN** the decision record or the audit entry of the use cannot be stored
- **THEN** the pass stays unused and nothing is stored

### Requirement: Refuse a bad reason

If the reason is empty, longer than 500 characters or holds a control character, then the server SHALL build no pass.

#### Scenario: Bad reason
- **WHEN** the reason is empty, too long or holds a control character
- **THEN** the constructor returns an error and no pass exists

### Requirement: Deny still refuses

If a write evaluation holds a deny, then the server SHALL refuse the write when a pass exists.

#### Scenario: Deny with a pass
- **WHEN** the evaluation has a deny and a valid pass exists
- **THEN** the decision refuses the write and consumes no pass

#### Scenario: Matched gate whose message does not render
- **WHEN** a deny gate or an approval gate matches, its message fails to render or its approval rule is missing, and a valid pass exists
- **THEN** the decision refuses the write and consumes no pass

#### Scenario: Store finds a wrong pass
- **WHEN** the store finds a pass of another ID, key or namespace, or an expired pass
- **THEN** the check in the transaction of the use refuses it, the pass stays unused, and the decision refuses the write with gate.unavailable

#### Scenario: Store returns a wrong pass
- **WHEN** a store skips the check and returns a pass of another ID, key or namespace, or an expired pass
- **THEN** the decision refuses the write with gate.unavailable

### Requirement: Fail closed without a store

If no pass store is wired, then the server SHALL refuse a write that sets break-glass with gate.unavailable.

#### Scenario: Default port
- **WHEN** a change sets break-glass and the default port is in use
- **THEN** the write is refused with gate.unavailable and no pass is used

### Requirement: Refuse a bad pass ID

If the pass ID of a change is not `bgp-` and 20 lowercase letters and digits, then the server SHALL refuse the write with a refusal of the kind ErrInvalid before any store call.

#### Scenario: Bad pass ID refuses with no store call
- **WHEN** the pass ID has another prefix or length, an upper-case letter, a space, a slash, SQL text, a control character or invalid UTF-8
- **THEN** the write is refused with a refusal of the kind ErrInvalid, the store is not called, no pass is used and no record is written

### Requirement: Only a person with a record holds a pass

If the principal of a change that names a pass is not a person or has no principal record, then the server SHALL refuse the write with a refusal of the kind ErrInvalid before any store call.

#### Scenario: A service names a pass
- **WHEN** a service, an agent or a principal with no record sends a change that names a pass
- **THEN** the write is refused with ErrInvalid and no pass is used

### Requirement: Pass a gate that nobody evaluated

When the engine does not answer and the write has a pass for unanswered gates, the server SHALL permit the write once under the rules of a gate in error. The decision record and the audit entry of the use SHALL name each gate that nobody evaluated.

#### Scenario: Pass for unanswered gates
- **WHEN** the engine does not answer and the pass was issued for a write that the engine did not answer for
- **THEN** the decision permits the write with the result warn, and the record names each unanswered gate

#### Scenario: Pass for a gate with a broken text
- **WHEN** the engine stops after the issue of a pass for a write that the engine answered for
- **THEN** the decision refuses the write, the pass stays unused, and the message says to ask for a new pass

#### Scenario: Another gate has an answer
- **WHEN** one gate has no answer and another gate denies the write or needs an approval
- **THEN** the decision refuses the write and uses no pass

#### Scenario: Answer that is not trusted
- **WHEN** the engine gives an answer that does not authenticate or does not match the request, and an enforced gate is valid
- **THEN** the decision refuses the write with gate.unavailable and uses no pass

#### Scenario: Answer that is not trusted with a broken gate only
- **WHEN** the engine gives such an answer, and the only enforced gate has a broken text
- **THEN** the decision refuses the write with gate.rule-failed and uses no pass
