# maintenance-reducing-routes Specification

## Purpose
This capability covers the list of the HTTP routes that only reduce access: they end, revoke, retire or disable, and they keep working in maintenance mode. The list is internal to the server. The maintenance gate of the runner management API and the idempotency middleware read it. For the installation API, the store transaction of each method decides the behavior in maintenance mode, and tests check that the list and those methods agree. It does not decide which routes reduce access; each route and its store method decide that.

## Requirements

### Requirement: The list of reducing routes agrees with the store in both directions

The list of the routes that only reduce access SHALL be internal to the server. Each write route of the installation API that answers success in maintenance mode SHALL be on the list, or SHALL be named in the test table of control-path writes with its reason. Each listed route of the installation API SHALL answer success in maintenance mode.

#### Scenario: A store method moves to the control path with no list entry
- **WHEN** a write route of the installation API answers success in maintenance mode and is not on the list and not in the table
- **THEN** `TestControlPathWritesAreOnTheList` fails and names the route

#### Scenario: A widening route is added to the list
- **WHEN** a route that grants or widens access is added to the list
- **THEN** `TestReducingRoutesAnswerInMaintenanceMode` fails, because the route answers 503 in maintenance mode
