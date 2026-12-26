## MODIFIED Requirements

### Requirement: Session ends with the claim

A proxy session SHALL authenticate nothing after its claim is no longer live, after a takeover, or after the runner is retired. The one exception is the records of the claim that ended the phase: the records route SHALL take them for at most 30 seconds after the end of the phase, unless the runner is retired.

#### Scenario: Takeover of the claim
- **WHEN** a takeover replaces the claim of a proxy session and the old proxy sends a request
- **THEN** the server refuses with `claim-lost`

#### Scenario: Assignment of another claim
- **WHEN** a proxy session sends a request that names the operation of another claim
- **THEN** the server uses the claim of the session only and returns nothing of the other claim

#### Scenario: Other request of an ended session
- **WHEN** a proxy session sends any request but its records after the end of its claim
- **THEN** the server refuses with `claim-lost` and returns nothing
