## ADDED Requirements

### Requirement: Trusted by default

The system SHALL use the protected image and show the pending change.

#### Scenario: Trusted by default

- **WHEN** a branch edits its image and an independent path gate passes
- **THEN** the system must use the protected image and show the pending change

### Requirement: Explicit choice

The system SHALL run only the trusted choice and require distinct consent for the proposed image.

#### Scenario: Explicit choice

- **WHEN** the reviewer approves trusted settings for a sensitive change
- **THEN** the system must run only the trusted choice and require distinct consent for the proposed image

### Requirement: Proposed settings

The system SHALL run that image for this preview only.

#### Scenario: Proposed settings

- **WHEN** an eligible independent reviewer approves the exact proposed image and all other gates pass
- **THEN** the system must run that image for this preview only

### Requirement: Solo operator

The system SHALL use permitted proposed settings without prompting or recording a fictitious approval.

#### Scenario: Solo operator

- **WHEN** an administrator selects automatic and no other gate holds
- **THEN** the system must use permitted proposed settings without prompting or recording a fictitious approval

### Requirement: Independent restrictions

The system SHALL withhold dispatch until all requirements pass and refuse any forbidden pool.

#### Scenario: Independent restrictions

- **WHEN** automatic mode encounters an outstanding path approval or a forbidden pool
- **THEN** the system must withhold dispatch until all requirements pass and refuse any forbidden pool

### Requirement: Scoped exemption

The system SHALL waive only that requirement and record the rule and actor while retaining wider requirements.

#### Scenario: Scoped exemption

- **WHEN** a verified actor matches the trusted exemption
- **THEN** the system must waive only that requirement and record the rule and actor while retaining wider requirements

### Requirement: Queued change

The system SHALL invalidate prior consent and withhold the grant.

#### Scenario: Queued change

- **WHEN** the head, identity, commands or resolved image changes before dispatch
- **THEN** the system must invalidate prior consent and withhold the grant

### Requirement: Unchanged authority

The system SHALL preserve consent after policy reevaluation and record the new provenance.

#### Scenario: Unchanged authority

- **WHEN** only a description changes or a routine rotation preserves known authority
- **THEN** the system must preserve consent after policy reevaluation and record the new provenance

### Requirement: Credential limits

The system SHALL ignore proposed rules and withhold write credentials in every mode.

#### Scenario: Credential limits

- **WHEN** a proposed file changes rules or requests write credentials
- **THEN** the system must ignore proposed rules and withhold write credentials in every mode
