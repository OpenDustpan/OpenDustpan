## ADDED Requirements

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
