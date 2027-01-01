## ADDED Requirements

### Requirement: One pass for each refused write

The server SHALL issue one pass at most for each decision record. The store SHALL decide it in the transaction that makes the pass. A backup holds no passes, so a restore MAY let a record of the last 24 hours give one more pass.

#### Scenario: Second request for one record
- **WHEN** a person asks for a pass with a decision record that already gave a pass, also a used or an expired one
- **THEN** the server answers 409 with `gate.pass-issued`, issues no pass and writes a denied audit entry

#### Scenario: Requests at the same time
- **WHEN** two requests for one decision record arrive at the same time
- **THEN** one of them gets a pass and the other gets 409 with `gate.pass-issued`

#### Scenario: The write is refused again
- **WHEN** the person tries the write again and a gate in error refuses it
- **THEN** the new decision record gives a new pass

### Requirement: An old refusal gives no pass

If the refusal of a decision record is more than 24 hours before the request, or more than 5 minutes after it, then the server SHALL issue no pass. The service and the store SHALL each check it.

#### Scenario: Old record
- **WHEN** a person asks for a pass with the decision record of a refusal of more than 24 hours ago
- **THEN** the server answers 409 with `gate.record-too-old`, issues no pass and writes a denied audit entry

#### Scenario: Record of the future
- **WHEN** the time of the decision record is more than 5 minutes after the time of the server that gets the request
- **THEN** the server answers 409 with `gate.record-too-old` and issues no pass
