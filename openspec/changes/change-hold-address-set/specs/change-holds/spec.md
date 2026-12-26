## ADDED Requirements

### Requirement: Hold on an address set

The server SHALL limit the change hold of an apply that held only apply claims to the address set that the server derives from the stored plan, and SHALL hold the whole unit when it cannot derive that set.

#### Scenario: Disjoint claim

- **WHEN** a new apply claim shares no address with the held set
- **THEN** the server accepts it

#### Scenario: Overlap

- **WHEN** a new apply claim shares an address with the held set
- **THEN** the server refuses it and names the ended claim and the address

#### Scenario: Set that the caller sent

- **WHEN** the address set of the claim differs from the set of the stored plan
- **THEN** the hold is on the whole unit
