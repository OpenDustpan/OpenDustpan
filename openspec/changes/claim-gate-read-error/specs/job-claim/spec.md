## ADDED Requirements

### Requirement: Claim with an unreadable gate

When the gate guard cannot read the gates of the unit of a job at the claim of a phase, the server SHALL log the error with the job ID and the unit, SHALL give the phase back, and SHALL NOT run the claim.

#### Scenario: Guard error then recovery
- **WHEN** the guard returns an error at the claim of a phase
- **THEN** the job is not failed, the phase has no claim, and the log holds the error at error level
- **AND** the claim after the guard reads the gates again takes the phase

#### Scenario: Cause not shown
- **WHEN** the guard returns an error with driver detail
- **THEN** the poll answer and the error of the claim hold no text of that detail
