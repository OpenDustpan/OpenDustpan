## ADDED Requirements

### Requirement: End mark of the records

The job proxy SHALL send an end mark after its last batch, with the number of records that it could not send. The server SHALL refuse each new batch and each other mark of the session after it.

#### Scenario: Batch after the mark
- **WHEN** a proxy session sends a batch with a new number after its end mark
- **THEN** the server refuses the batch and stores nothing

#### Scenario: Another log after the mark
- **WHEN** a second proxy session of the same claim opens a proxy log after the end mark of the first one
- **THEN** the server refuses it

#### Scenario: Mark sent again
- **WHEN** the job proxy sends the same end mark again
- **THEN** the server answers as for the first time and writes no other audit entry

#### Scenario: Mark that names another number of batches
- **WHEN** an end mark names a number that is not the number of the stored batches
- **THEN** the server refuses the mark

#### Scenario: End mark with no number
- **WHEN** an end mark has no number of missing records, or has it under a name that the server does not know
- **THEN** the server refuses the end mark with 400, and the phase does not show its records as complete

### Requirement: Records after the end of the phase

The server SHALL take the records and the end mark of the proxy session that ended the phase for at most 30 seconds after the end, with the same limits as each other batch, and SHALL write one audit entry for each of them. It SHALL refuse the batch when a request in it started after the end of the phase.

#### Scenario: Records in time
- **WHEN** a batch comes 10 seconds after the end of the phase
- **THEN** the server stores its records, and the audit log holds one more entry with the counts of this batch

#### Scenario: Records too late
- **WHEN** a batch comes more than 30 seconds after the end of the phase
- **THEN** the server refuses it with `claim-lost` and stores nothing

#### Scenario: Request after the end
- **WHEN** a late batch holds a request that started after the end of the phase
- **THEN** the server refuses the whole batch with `request-after-end`, and the job proxy sends the records before that request in a smaller batch

#### Scenario: Session of a replaced claim
- **WHEN** the proxy session of a claim that a later claim replaced sends a batch after the end of the phase, also when the later claim opened no proxy log
- **THEN** the server refuses it with `claim-lost`

### Requirement: The job shows records that are not complete

The server SHALL show for each phase with a job proxy if its connection records are complete, and the number of missing records when the job proxy named it.

#### Scenario: Records are missing
- **WHEN** the end mark names 12 missing records
- **THEN** the job shows that the connection records are not complete, with the number 12

#### Scenario: Mark while the phase runs
- **WHEN** an end mark names no missing record and the phase has not ended
- **THEN** the job shows that the records are pending

#### Scenario: No end mark
- **WHEN** no end mark came in the 30 seconds after the end of the phase
- **THEN** the job shows that the connection records are not complete, with no number

#### Scenario: A later claim opened no log
- **WHEN** one claim of the phase sent its mark with no missing record, and a later claim ran a step and opened no proxy log
- **THEN** the job shows that the connection records are not complete, with no number

#### Scenario: No proxy rule
- **WHEN** the unit of the claim has no proxy rule
- **THEN** the server opens no proxy log, and the job shows no connection records for the phase
