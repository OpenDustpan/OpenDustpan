## ADDED Requirements

### Requirement: Last batch of the records

The job proxy SHALL mark its last batch and name the number of records that it could not send. The server SHALL refuse each other batch of the session after it.

#### Scenario: Batch after the last one
- **WHEN** a proxy session sends a batch with a new number after its last batch
- **THEN** the server refuses the batch and stores nothing

#### Scenario: Last batch sent again
- **WHEN** the job proxy sends its last batch again with the same content
- **THEN** the server answers as for the first time and counts nothing again

### Requirement: Last batch after the end of the phase

The server SHALL take the last batch of a proxy session for at most 30 seconds after the end of the phase, with the same limits as each other batch, and SHALL write one audit entry for it. It SHALL refuse the batch when a record has a time after the end of the phase.

#### Scenario: Last batch in time
- **WHEN** the last batch comes 10 seconds after the end of the phase
- **THEN** the server stores its records, and the audit log holds one more entry with the counts of this batch

#### Scenario: Last batch too late
- **WHEN** the last batch comes more than 30 seconds after the end of the phase
- **THEN** the server refuses it with `claim-lost` and stores nothing

#### Scenario: Request after the end
- **WHEN** a late batch holds a record with a time after the end of the phase
- **THEN** the server refuses the whole batch

#### Scenario: Batch that is not the last one
- **WHEN** a batch without the mark of the last batch comes after the end of the phase
- **THEN** the server refuses it with `claim-lost`

### Requirement: The job shows records that are not complete

The server SHALL show for each phase with a job proxy if its connection records are complete, and the number of missing records when the job proxy named it.

#### Scenario: Records are missing
- **WHEN** the last batch names 12 missing records
- **THEN** the job shows that the connection records are not complete, with the number 12

#### Scenario: No last batch
- **WHEN** no last batch came in the 30 seconds after the end of the phase
- **THEN** the job shows that the connection records are not complete, with no number
