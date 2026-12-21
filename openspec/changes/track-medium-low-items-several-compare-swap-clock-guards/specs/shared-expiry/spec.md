## ADDED Requirements

### Requirement: The lease of a Pulumi update follows the database clock

The server SHALL decide whether the lease of a Pulumi update is live with the time of the database, read in the statement that reads the update. It SHALL count the end of a new or renewed lease from that time. The clock of the instance SHALL NOT change the decision or the end.

#### Scenario: An instance with a fast clock
- **WHEN** the clock of an instance is one hour ahead and a CLI renews a live lease through it
- **THEN** the renewal succeeds, and the new end is the requested time after the time of the database

#### Scenario: An instance with a slow clock
- **WHEN** the clock of an instance is one hour behind and a CLI writes with a lease that ended on the database clock
- **THEN** the server refuses the write with the error of an expired lease and stores nothing

### Requirement: A stored session follows the database clock

The server SHALL decide the idle limit and the maximum length of a stored console session with the time of the database, read in the statement that reads the session. The start time of a session SHALL come from the database clock.

#### Scenario: Skewed instances
- **WHEN** a session is past its idle limit on the database clock and a request arrives at an instance with a clock one hour behind
- **THEN** the server refuses the session

#### Scenario: A session from a fast instance
- **WHEN** an instance with a clock one hour ahead starts a session
- **THEN** the session ends its maximum length after the time of the database, not one hour later

### Requirement: A stored sign-in request follows the database clock

The server SHALL decide the expiry of a stored sign-in request with the time of the database, read in the statement that takes the request. The request SHALL work once, also when it expired.

#### Scenario: A callback at a skewed instance
- **WHEN** a request expired on the database clock and the callback arrives at an instance with a clock one hour behind
- **THEN** the server refuses the callback and the request is gone
