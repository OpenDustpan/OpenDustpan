## ADDED Requirements

### Requirement: The refusal of a damaged job names its unit

When the server refuses a request for a job whose stored body it cannot read, and the caller has `job:read` on the unit of the job, the 409 `job.damaged` SHALL name in `errorArgs` the unit with its ID, its tool and its name, and the state of the row. The unit SHALL come from the unit ID column of the row and the inventory, and the state from the state column, never from the body. For a deleted unit, the right is `job:read` on the namespace, and the answer SHALL have the ID and `deleted`, with an empty tool and name. The server SHALL leave out a state that it does not know. A caller without `job:read` on the unit SHALL get the answer for an unknown job.

#### Scenario: A caller who may read the job
- **WHEN** a caller with `job:read` on the unit of a damaged job reads the job
- **THEN** the server answers 409 `job.damaged` with the unit of the inventory and the state of the row

#### Scenario: A caller who may not read the job
- **WHEN** a caller without `job:read` on the unit of a damaged job reads the job
- **THEN** the server answers the same 404 as for an unknown job, with no unit

#### Scenario: The unit of the damaged job is deleted
- **WHEN** a caller with `job:read` on the namespace reads a damaged job whose unit is deleted
- **THEN** the 409 has the ID of the unit and `deleted`, and no name
- **AND** a caller with `job:read` on another unit only gets the 404 for an unknown job

#### Scenario: A false unit name in the damaged body
- **WHEN** the damaged body holds a unit name that is not the name of the unit
- **THEN** the answer has the name of the inventory, and not the name in the body
