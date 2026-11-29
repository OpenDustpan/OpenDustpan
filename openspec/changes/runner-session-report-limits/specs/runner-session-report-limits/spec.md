## ADDED Requirements

### Requirement: bound log chunks

When a launcher sends a log chunk, the server SHALL refuse the chunk when it has more than 65536 bytes.

#### Scenario: chunk at the bound stored
- **WHEN** a log chunk has exactly 65536 bytes
- **THEN** the server stores the chunk and answers 204.

#### Scenario: oversize chunk refused
- **WHEN** a log chunk has 65537 bytes
- **THEN** the server answers 400 `invalid` with the message "a log chunk has at most 65536 bytes", stores nothing, and the refusal reason is `chunk-too-large`.

#### Scenario: oversize chunk is not read to the end
- **WHEN** a client sends a chunk body of 8 MiB
- **THEN** the server reads at most 65537 bytes of the body.

### Requirement: keep first exit code

When a launcher reports the exit of a step that already has an exit code, the server SHALL keep the first code.

#### Scenario: same code is accepted
- **WHEN** a launcher reports the same exit code twice
- **THEN** the server answers 204 and changes nothing.

#### Scenario: other code refused
- **WHEN** a launcher reports exit code 1 after exit code 0
- **THEN** the server answers 409 `conflict` and the stored code stays 0.

### Requirement: audit refused reports

When the server refuses a log chunk or an exit report, the server SHALL write one audit entry with the claim, the job, the step and the reason.

#### Scenario: refused exit report audited
- **WHEN** the server refuses an exit report for a lost claim or for another exit code
- **THEN** the audit log holds one entry with the action `runner.step.end-refused`, the claim, the job, the step and the reason.

#### Scenario: refused chunk audited
- **WHEN** the server refuses a log chunk of 65537 bytes
- **THEN** the audit log holds one entry with the action `runner.log.refused` and the reason `chunk-too-large`.
