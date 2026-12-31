## ADDED Requirements

### Requirement: Tell owners about a change to shared behaviour

When a global or shared setting changes the behaviour of rules or jobs, the server SHALL notify owners of affected units of the change and its consequence.

#### Scenario: Only the effective change reaches the owner
- **GIVEN** a shared setting that changes jobs of one unit while another unit keeps its effective behaviour
- **WHEN** an administrator saves the change
- **THEN** the first unit's owners receive the setting name and an explanation of what changes for their jobs
- **AND** owners of the unaffected unit receive no notice about it

#### Scenario: Retry after a successful save
- **WHEN** the server processes the same committed change again
- **THEN** a recipient does not get a second notice for the same effect
