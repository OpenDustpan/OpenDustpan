## ADDED Requirements

### Requirement: Job actions in the built-in data roles

The server SHALL give the built-in data roles the job actions as a chain: `viewer` holds `job:read`; `planner` holds the actions of `viewer`, `unit:run-plan`, `job:read-plans` and `job:read-logs`; `writer` holds the actions of `planner`; `maintainer` holds the actions of `writer`, `unit:define-steps` and `namespace:manage-runners`.

#### Scenario: Writer starts a plan
- **WHEN** a person with the role `writer` on a namespace starts a plan job
- **THEN** the authorizer allows `unit:run-plan` on the unit

#### Scenario: Planner cannot apply
- **WHEN** a person with only the role `planner` asks for the start of an apply job
- **THEN** the authorizer refuses `unit:run-apply`

### Requirement: Admin holds the job start actions

The server SHALL classify `unit:run-apply`, `unit:run-destroy` and `unit:write-back` in the data family, so that `admin` holds them.

#### Scenario: Admin starts an apply job
- **WHEN** a person with the role `admin` on a namespace asks for the start of an apply job on a unit of the namespace
- **THEN** the authorizer allows `unit:run-apply` on the unit

### Requirement: Runner and audit actions in the built-in roles

The server SHALL give `server:manage-audit` to `installation-operator` and `site-administrator`. No built-in role SHALL hold `runner:join` or `runner:claim`.

#### Scenario: Site administrator changes the audit checkpoints
- **WHEN** a person with the role `site-administrator` changes the audit checkpoints
- **THEN** the authorizer allows `server:manage-audit` on the installation

### Requirement: Custom roles hold the job start actions

The server SHALL accept `unit:run-apply`, `unit:run-destroy`, `unit:write-back`, `job:read-plans` and `job:read-logs` in a custom role, and SHALL refuse `runner:join` and `runner:claim` in a custom role with `400` and an unknown action.

#### Scenario: Custom role with the apply action
- **WHEN** an administrator creates a custom role that holds `unit:run-apply`
- **THEN** the server creates the role
