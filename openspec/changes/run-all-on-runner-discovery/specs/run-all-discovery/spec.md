## ADDED Requirements

### Requirement: discovery-job-kind

The jobs API SHALL start a discovery job when the request names the kind `discovery`, a code location with a directory, a runner pool and a profile, and no unit. Only the constructor of a discovery job SHALL make a job spec with no unit.

#### Scenario: Start a discovery job
- **WHEN** a principal sends `POST /api/dustpan/v1/namespaces/{namespace}/jobs` with the kind `discovery`, a location, a pool and a profile
- **THEN** the server returns 201 with a job of the kind `discovery` and the effective step timeout.

#### Scenario: A unit job with no unit is refused
- **WHEN** a start request of the kind `unit` names no unit
- **THEN** the server refuses it with `job.ErrInvalid` and starts no job.

### Requirement: discovery-grant

The store SHALL write one grant row in the transaction of the start of a discovery job, with the holder the job principal, the role `changeorder:author`, the object the namespace of the job and the condition the job-ID claim. The store SHALL end the grant in the transaction of the job end.

#### Scenario: The grant ends with the job
- **WHEN** a discovery job ends and its token then calls the change order create route
- **THEN** the server denies the call and writes an audit entry with the outcome denied.

#### Scenario: The token of another job is denied
- **WHEN** the token of another job calls the change order create route with the job-ID of a discovery job
- **THEN** the server denies the call and writes an audit entry with the outcome denied.

### Requirement: discovery-commands

The launcher SHALL run `terragrunt find --json --dag --dependencies` in the directory of the discovery job, and `tofu init` and `tofu workspace show` in each unit, in the job sandbox, on the source snapshot of the job.

#### Scenario: Three units are found
- **WHEN** a discovery job runs on a directory with 3 Terragrunt units, where unit `b` depends on unit `a` and unit `c` depends on unit `b`
- **THEN** the shim attaches revision 1 with 3 units and the edges `b` to `a` and `c` to `b`.

#### Scenario: A path escape is refused
- **WHEN** the directory of a discovery job escapes the source snapshot, also through a symlink
- **THEN** the launcher refuses the step with the code `run.discovery-refused`, reads no file outside the snapshot, and the job ends `failed`.

### Requirement: discovery-limits

The shim SHALL refuse a run with more than 100 units, or with a unit of another namespace, before the attach, with the code `run.discovery-refused`. The discovery step SHALL use the step timeout of the job.

#### Scenario: More than 100 units
- **WHEN** discovery finds 101 units
- **THEN** the job ends `failed` with `run.discovery-refused`, the text names the count 101, the limit 100 and the path, and no change order exists.

#### Scenario: A unit of another namespace
- **WHEN** a unit names a workspace of another namespace
- **THEN** the job ends `failed` with `run.discovery-refused`, the text names the unit path and its namespace, and no change order exists.

#### Scenario: The attach checks stay as a second layer
- **WHEN** an attach with 101 units or a unit of another namespace reaches the change order service with no shim check
- **THEN** the service refuses it with `changeorder.ErrInvalid` and writes the audit entry of the refusal.

### Requirement: discovery-record

The shim SHALL create the change order and attach revision 1 with the job token. The change order SHALL record the ID of the discovery job, and the requester of the job SHALL be its author. There SHALL be no other discovery record.

#### Scenario: The developer reads the change order
- **WHEN** a discovery job over 3 units ends
- **THEN** `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}` shows 3 units, the edges, the discovery job ID and the requester as the author, and no state version exists.

### Requirement: discovery-unit-id

The store SHALL resolve the workspace name of each unit to its stable unit ID in the attach transaction and SHALL store the ID only. A name with no workspace SHALL fail the attach.

#### Scenario: A workspace that does not exist
- **WHEN** a unit names a workspace that does not exist in the namespace
- **THEN** the attach fails with `changeorder.ErrInvalid`, the text names the unit path, the workspace name and `POST /api/v2/organizations/{organization}/workspaces`, and the job ends `failed`.

#### Scenario: A renamed workspace keeps its unit
- **WHEN** a workspace of revision 1 is renamed after the attach
- **THEN** the change order still shows the same stable unit ID for that unit.

### Requirement: revision-edges

A revision that discovery makes SHALL store the dependency edges between its units. The server SHALL refuse an edge list with a cycle, a self edge, a repeated edge or a unit outside the revision.

#### Scenario: A cycle is refused
- **WHEN** an attach names the edges `a` to `b` and `b` to `a`
- **THEN** the server refuses it with `changeorder.ErrInvalid`, names the units of the cycle, and stores no revision.
