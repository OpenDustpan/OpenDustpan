## ADDED Requirements

### Requirement: discovery-plan-fanout

When a discovery job attaches revision 1, the change order core SHALL start one plan job for each unit of the revision, with the author of the change order as the actor.

#### Scenario: Three units give three plan jobs
- **WHEN** a discovery job attaches revision 1 with 3 units
- **THEN** the change order has 3 plan jobs, each on a distinct unit, each with the author as its actor.

#### Scenario: The author has no plan action on a unit
- **WHEN** the author has no `unit:run-plan` on 1 of 3 units
- **THEN** the plan of that unit is `failed` with the reason `denied`, the record names the missing action, the change order is `plan-failed`, and the server writes an audit entry with the outcome denied.

#### Scenario: The discovery token starts no plan job
- **WHEN** the token of a discovery job asks the job service to start a plan job of a unit
- **THEN** the server denies it and writes an audit entry with the outcome denied.

### Requirement: discovery-apply-fanout

When a person asks for the apply of an approved change order that discovery made, the change order core SHALL start one apply job for each unit whose plan has a change. Each apply job SHALL name the stored plan of the plan job of the same unit.

#### Scenario: One unit has no change
- **WHEN** the approved revision has 3 unit plans and 1 has no change
- **THEN** the core starts 2 apply jobs, and each names the stored plan of its unit.

#### Scenario: Each apply writes only its own workspace
- **WHEN** a real runner runs the apply jobs of 3 units
- **THEN** each apply job holds the lock of its own workspace and writes 1 state version and 1 history entry of its own workspace.
