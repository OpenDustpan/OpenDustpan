## ADDED Requirements

### Requirement: One switch read for each request

The server SHALL read the switch of the IP allowlists one time for each credentialed request, and the gate of the object checks of that request SHALL use the value for at most 30 seconds. A failed read SHALL leave no value, and the gate SHALL then read the switch and deny when it cannot.

#### Scenario: Value in the context
- **WHEN** the admit step read the switch and an object check runs in the same request
- **THEN** the gate does not read the switch again, and a switch that is on still checks the list

#### Scenario: Stale value
- **WHEN** the value in the context is older than 30 seconds
- **THEN** the gate reads the switch, and an unreadable switch denies
