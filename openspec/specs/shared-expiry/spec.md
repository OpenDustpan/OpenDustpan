# shared-expiry Specification

## Purpose
Several instances share one database. An end time that they all check must follow one clock, so that the clock of one host cannot end a lease early or keep it alive.

## Requirements

### Requirement: The lease of a Pulumi update follows the database clock

The server SHALL decide whether the lease of a Pulumi update is live with the time of the database, read in the statement that reads the update. It SHALL count the end of a new or renewed lease from that time. The clock of the instance SHALL NOT change the decision or the end.

#### Scenario: An instance with a fast clock
- **WHEN** the clock of an instance is one hour ahead and a CLI renews a live lease through it
- **THEN** the renewal succeeds, and the new end is the requested time after the time of the database

#### Scenario: An instance with a slow clock
- **WHEN** the clock of an instance is one hour behind and a CLI writes with a lease that ended on the database clock
- **THEN** the server refuses the write with the error of an expired lease and stores nothing
