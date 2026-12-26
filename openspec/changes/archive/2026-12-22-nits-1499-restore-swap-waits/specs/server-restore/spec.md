## ADDED Requirements

### Requirement: A restore that waits for the swap lock logs one warning

While a restore swap on PostgreSQL waits for the swap lock, the server SHALL log one warning after 500 ms. The wait counts all lock attempts of one swap. The warning SHALL hold no restore data.

#### Scenario: Swap waits past 500 ms
- **WHEN** a swap waits more than 500 ms behind the snapshot read of a backup
- **THEN** the server logs one warning, and the swap commits after the read ends

#### Scenario: Short wait
- **WHEN** a swap gets the lock before 500 ms
- **THEN** the server logs no warning

#### Scenario: Many attempts
- **WHEN** the same swap tries the lock again after the warning
- **THEN** the server logs no second warning
