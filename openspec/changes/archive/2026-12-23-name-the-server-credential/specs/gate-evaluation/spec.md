## ADDED Requirements

### Requirement: The credential kind of the server
The gates, the access limits and the approval rules SHALL read work that the server starts by itself with the credential kind `server`. A principal with this credential that is not of the kind `service` SHALL be refused. A service principal with this credential that is not a housekeeping principal SHALL meet each access limit of the object.

#### Scenario: Automatic start under a limit for every service
- **WHEN** a limit forbids an action to every service, and the server asks for that action as a run-as service principal
- **THEN** the call is refused with `gate.limited`

#### Scenario: Person with the credential of the server
- **WHEN** a request principal of the kind `person` has the credential `server`
- **THEN** the gates refuse it
