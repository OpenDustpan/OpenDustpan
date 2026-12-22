## ADDED Requirements

### Requirement: a canceled request stops the decode and the resource list

The server SHALL check the context of the request while it decodes a state: once for each 64 KiB that it reads, and again after the decode. The resource list SHALL check the context before each resource of the previous version and of the current version. When the context has ended, the server SHALL stop the work and SHALL NOT go on with the next step. A canceled decode of the previous version SHALL stop the list, and SHALL NOT count as a previous version that does not decode.

#### Scenario: cancel during the decode of a state near the size cap
- **WHEN** the request ends while the server decodes a version near the size cap
- **THEN** the decode stops at the next read of 64 KiB, and the list walks no resource

#### Scenario: cancel during the walk of the resources
- **WHEN** the request ends while the list walks the resources of the previous or the current version
- **THEN** the list stops before the next resource and answers no page

#### Scenario: deadline during the decode of a masked read
- **WHEN** the deadline of a masked read passes while the server decodes the state
- **THEN** server answers 504 with the code `state.read-timeout`, and does not answer that the state cannot be read

#### Scenario: cancel during the decode of the previous version
- **WHEN** the request ends while the server decodes the previous version
- **THEN** the list stops, and does not mark every resource as changed

### Requirement: documented cost of a resource list at the size cap

The guide of state versions SHALL give the measured memory and time of one resource list with both versions near the size cap of a version.

#### Scenario: an operator sizes the server
- **WHEN** an operator reads the guide of state versions
- **THEN** the guide gives the memory that one list allocates and its time, for a state with large values and for a state with many small values
