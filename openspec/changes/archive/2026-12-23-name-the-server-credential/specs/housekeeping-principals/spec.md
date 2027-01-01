## ADDED Requirements

### Requirement: An access limit stops the housekeeping only by name
A housekeeping principal SHALL act with the credential kind `server`. An access limit SHALL hold for it only when the text of the limit holds the value `"server"`. The server SHALL refuse to save a limit that names a housekeeping principal by its ID and does not hold that value.

#### Scenario: Limit for every service
- **WHEN** a limit of the installation forbids every action to each principal of the kind `service`, and the token sweep runs
- **THEN** the sweep runs as before

#### Scenario: Limit that names the server
- **WHEN** a limit of the installation forbids every action when `context.principal.credential == "server"`, and the token sweep runs
- **THEN** the sweep is refused

#### Scenario: Limit that names a housekeeping principal alone
- **WHEN** a person saves a limit that names `prn-housekeeping-token-sweep` and not `"server"`
- **THEN** the save answers 422 `gate.invalid`, stores nothing, and the message gives the clause to add

#### Scenario: Stored limit that cannot be read
- **WHEN** the engine cannot read or refuses a stored limit and a housekeeping principal does an action in its scope
- **THEN** the call is refused
