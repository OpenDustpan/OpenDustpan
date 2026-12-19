## ADDED Requirements

### Requirement: The job list names each damaged row

The job list SHALL answer, for each stored job row of the page that the server cannot decode and whose unit the caller may list, the job ID, the kind of the damage, the state of the row and the unit. Each value SHALL come from a column of the row or from the inventory, and never from the body of the row. The count `damaged` SHALL equal the number of these entries.

#### Scenario: A damaged row of a unit that the caller may list
- **WHEN** a caller who may list the unit of a damaged job row lists the jobs of the namespace
- **THEN** the answer has the row in `damagedJobs.rows` with its ID, its reason, its state and its unit, and not in `jobs`

#### Scenario: A damaged row of a unit that the caller may not list
- **WHEN** a caller who may not list the unit of a damaged job row lists the jobs of the namespace
- **THEN** the answer has neither the row in `damagedJobs.rows` nor the row in the count `damaged`
