## ADDED Requirements

### Requirement: Blueprint actions in the built-in roles

The server SHALL give `blueprint:read` to each built-in role that holds `unit:read`. Of the roles of a namespace, only `admin` SHALL hold `blueprint:publish` and `blueprint:retire`. A custom role SHALL accept each of the three actions.

#### Scenario: Namespace administrator publishes a blueprint
- **WHEN** a person with the role `admin` on a namespace writes a draft and publishes it
- **THEN** the server answers `200` and then `201`

#### Scenario: Viewer cannot publish
- **WHEN** a person with only the role `viewer` on a namespace publishes a draft
- **THEN** the server answers `403`

### Requirement: The model connection is an operator action

The server SHALL give `server:manage-agent` to `installation-operator` and `site-administrator`, and to no other built-in role.

#### Scenario: Operator stores a model key
- **WHEN** a person with the role `installation-operator` stores a secret item of the model connection
- **THEN** the server answers `201`

#### Scenario: Namespace administrator cannot store a model key
- **WHEN** a person with only the role `admin` on a namespace stores a secret item of the model connection
- **THEN** the server answers `403`

### Requirement: Each action of a served route has a holder

Each action that a served route declares SHALL be held by a built-in role that a person can have, or be an action of each signed-in principal, or have a written reason why no role holds it.

#### Scenario: A new route with an unclassified action
- **WHEN** a route declares an action that no family lists and that has no written reason
- **THEN** a test fails and names the route and the action
