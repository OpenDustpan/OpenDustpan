## ADDED Requirements

### Requirement: Hold on an address set

The server SHALL limit the change hold of an apply that held only apply claims to the address set that the server derives from the stored plan, and SHALL hold the whole unit when it cannot derive that set.

#### Scenario: Disjoint claim

- **WHEN** a new apply claim shares no address with the held set
- **THEN** the server accepts it

#### Scenario: Overlap

- **WHEN** a new apply claim shares an address with the held set
- **THEN** the server returns HTTP 409 and names the ended claim, the address and the command to release the hold

#### Scenario: The job takes the state lock after an apply claim

- **WHEN** a job with an address set takes the state lock during a changing step
- **THEN** the transaction that grants the lock widens the scope to the whole unit

#### Scenario: A later claim cannot narrow the scope

- **WHEN** a job that held the state lock during a changing step now holds only an apply claim
- **THEN** the scope stays on the whole unit

#### Scenario: Set that the caller sent

- **WHEN** the address set of the claim differs from the set of the stored plan
- **THEN** the hold is on the whole unit
