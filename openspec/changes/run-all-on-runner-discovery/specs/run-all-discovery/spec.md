## ADDED Requirements

### Requirement: discovery-job-kind

The jobs API SHALL start a discovery job when the request names the kind `discovery`, a code location with a directory, a runner pool and a profile, and no unit. Only the constructor of a discovery job SHALL make a job spec with no unit.

#### Scenario: Start a discovery job
- **WHEN** a principal sends `POST /api/dustpan/v1/namespaces/{namespace}/jobs` with the kind `discovery`, a location, a pool and a profile
- **THEN** the server returns 201 with a job of the kind `discovery` and the effective step timeout.

#### Scenario: A unit job with no unit is refused
- **WHEN** a start request of the kind `unit` names no unit
- **THEN** the server answers 422 with `job.invalid`, starts no job and writes an audit entry with the outcome denied.

#### Scenario: A bad directory is refused
- **WHEN** a discovery start request names a directory that is empty, absolute, has a `..` part, or has a control character
- **THEN** the server answers 422 with `job.invalid`, starts no job and writes an audit entry with the outcome denied.

#### Scenario: Other bad start input is refused
- **WHEN** a start request names a kind other than `unit` or `discovery`, a discovery start names a unit, or a discovery start has an empty pool or profile
- **THEN** the server answers 422 with `job.invalid`, starts no job and writes an audit entry with the outcome denied.

#### Scenario: The runner refuses a bad directory
- **WHEN** the runner gets a discovery job spec with a bad or empty directory
- **THEN** the runner runs no step, the job ends `failed`, and the job audit entry names `job.invalid`.

### Requirement: discovery-start-action

The jobs API SHALL check the NEW action `namespace:start-run-all` on the namespace to start and to cancel a discovery job, and `job:read` on the namespace to read it. A grant of `site-administrator` on `@server` SHALL reach the action in a namespace only when `access.installationGrantsReachNamespaces` is `true`.

#### Scenario: A caller without the action is refused
- **WHEN** a principal without `namespace:start-run-all` on the namespace starts a discovery job
- **THEN** the server answers 403 with `access.denied`, starts no job and writes an audit entry with the outcome denied.

#### Scenario: A site administrator on the installation, setting true
- **WHEN** `access.installationGrantsReachNamespaces` is `true` and a principal with `site-administrator` on `@server` starts a discovery job in a namespace
- **THEN** the server returns 201 with a job of the kind `discovery`.

#### Scenario: A site administrator on the installation, setting false
- **WHEN** `access.installationGrantsReachNamespaces` is `false` and a principal with `site-administrator` on `@server` starts a discovery job in a namespace
- **THEN** the server answers 403 with `access.denied`, starts no job and writes an audit entry with the outcome denied.

### Requirement: discovery-start-action-roles

Each built-in role with `unit:run-plan` SHALL hold `namespace:start-run-all`, except `agent-tools`. These are the built-in roles that hold `changeorder:author` (ADR 197 decision 3), except `agent-tools`. `agent-tools` holds `unit:run-plan`, so it holds `changeorder:author`, and it SHALL NOT hold `namespace:start-run-all`. `admin` and `site-administrator` SHALL hold it, as they hold every other data action. No housekeeping role SHALL hold it.

#### Scenario: An admin of the namespace
- **WHEN** a principal with `admin` on the namespace starts a discovery job
- **THEN** the server returns 201 with a job of the kind `discovery`.

#### Scenario: A housekeeping role does not reach it
- **WHEN** a housekeeping principal with its role on `@server` starts a discovery job in a namespace
- **THEN** the server answers 403 with `access.denied`, starts no job and writes an audit entry with the outcome denied.

#### Scenario: The agent-tools role does not hold it
- **WHEN** the built-in role `agent-tools` is read from the role catalog
- **THEN** it holds `unit:run-plan` and `changeorder:author`, and does not hold `namespace:start-run-all`.

#### Scenario: The role sets match
- **WHEN** the built-in roles that hold `namespace:start-run-all` are compared with the built-in roles that hold `changeorder:author`
- **THEN** the only difference is `agent-tools`.

### Requirement: discovery-agent-refused

An agent principal SHALL NOT start a discovery job or make a change order through one. Dusty SHALL propose a change order only through the confirm path of ADR 402. The jobs API SHALL refuse a discovery start by a principal of the kind agent before the job exists. Each layer SHALL stop it alone, and each refusal SHALL write an audit entry with the outcome denied.

#### Scenario: The jobs API refuses an agent start
- **WHEN** a principal of the kind agent with a grant that holds `namespace:start-run-all` starts a discovery job
- **THEN** the server answers 403, makes no job and writes an audit entry with the outcome denied.

### Requirement: discovery-agent-refused-later-layers

The token rule SHALL refuse a discovery token whose starter is an agent. The change order create SHALL keep its refusal of an agent principal with `ErrAgentDenied`. Each of these layers SHALL stop it alone, also when the jobs API check is skipped, and each refusal SHALL write an audit entry with the outcome denied.

#### Scenario: The token rule refuses an agent starter
- **WHEN** the jobs API check is skipped and the token of a discovery job whose starter is an agent calls the change order create route
- **THEN** the token rule denies the call before the next authorizer is asked, and writes an audit entry with the outcome denied.

#### Scenario: The change order create refuses an agent
- **WHEN** the jobs API check and the token rule are skipped and an agent principal calls the change order create of the service
- **THEN** the service returns `ErrAgentDenied`, makes no change order and writes an audit entry with the outcome denied.

### Requirement: discovery-token-limit

The token of a discovery job SHALL have no stored grant. It SHALL act as the starting principal, with the grants of that principal. The server SHALL limit it to the namespace of the job and to the change order of this job: it SHALL create that change order one time and attach revisions to it, and SHALL do nothing else. The token SHALL end at the job end or at its expiry, whichever comes first.

#### Scenario: A second create is denied
- **WHEN** the token of a discovery job that already created its change order calls the change order create route again
- **THEN** the server denies the call and writes an audit entry with the outcome denied.

#### Scenario: Another change order is denied
- **WHEN** the token of a discovery job attaches a revision to a change order of another job
- **THEN** the server denies the call and writes an audit entry with the outcome denied.

#### Scenario: The token ends with the job
- **WHEN** a discovery job ends and its token then calls the change order create route
- **THEN** the server returns 401 with `identity.ErrJobTokenEnded`, and the authentication step of the change order route writes an audit entry with the outcome denied. The entry holds neither the token nor its digest.

#### Scenario: The token expires before the job ends
- **WHEN** the token of a running discovery job expires and the shim then attaches a revision
- **THEN** the server returns 401 with `identity.ErrJobTokenEnded`, attaches no revision, and the authentication step of the change order route writes an audit entry with the outcome denied. The entry holds neither the token nor its digest.

### Requirement: discovery-token-no-unit-action

The token rule SHALL deny each unit action of a discovery token before it asks the next authorizer. The pass-through of `unit:read-outputs` and `unit:read-secrets` that a unit job token has SHALL NOT apply to a discovery token.

#### Scenario: Unit reads and writes are denied
- **WHEN** the token of a discovery job calls `unit:read-secrets`, `unit:read-outputs` or `unit:write` on a unit of its namespace, and the next authorizer would allow each call
- **THEN** the server denies each call and writes an audit entry with the outcome denied.

### Requirement: discovery-one-order

The store SHALL allow one change order for each discovery job, with a partial unique index on the discovery job ID in both dialects. The create SHALL write the job ID in its own transaction. A second create with the same job ID SHALL fail with `changeorder.ErrDiscoveryOrderExists`.

#### Scenario: Two parallel creates
- **WHEN** two creates with the same discovery job ID reach the store at the same time, with the token rule and the service checks skipped
- **THEN** exactly one create succeeds, the other fails with `changeorder.ErrDiscoveryOrderExists`, and one change order exists.

### Requirement: discovery-cancel

Only `namespace:start-run-all` on the namespace SHALL cancel a discovery job. `job:cancel` SHALL NOT cancel it, and `job:approve` SHALL NOT apply to it.

#### Scenario: job:cancel does not cancel a discovery job
- **WHEN** a principal with `job:cancel` and without `namespace:start-run-all` on the namespace cancels a discovery job
- **THEN** the server answers 403 with `access.denied`, the job keeps running, and the server writes an audit entry with the outcome denied.

#### Scenario: job:approve does not apply to a discovery job
- **WHEN** a principal with `job:approve` on the namespace approves a discovery job
- **THEN** the server refuses the call, the job state does not change, and the server writes an audit entry with the outcome denied.

### Requirement: discovery-author-check

At the create and at each attach, the server SHALL check `changeorder:author` of the starting principal on each discovered unit. A unit that the starter can read and cannot author SHALL refuse the attach with 403, and the error SHALL name the unit. A unit that the starter cannot read SHALL get the same answer as an unknown unit.

#### Scenario: A unit the starter cannot author
- **WHEN** discovery finds 3 units, and the starter holds `changeorder:read` on the 3 units and `changeorder:author` on 2 of them
- **THEN** the attach fails with 403, the text names the third unit, no revision is attached, the job ends `failed`, and the server writes an audit entry with the outcome denied.

#### Scenario: A unit the starter cannot read
- **WHEN** discovery finds 3 units, and the starter cannot read the third unit
- **THEN** the attach fails with 400 and `changeorder.invalid`, with the same message and index as an unknown unit, no revision is attached, the job ends `failed`, and the server writes an audit entry with the outcome denied.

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

### Requirement: discovery-job-id-from-token

The server SHALL take the discovery job ID of a change order only from the job token of the caller, never from the request body. The handler of the create SHALL refuse a body that carries a job ID field. Each layer SHALL refuse alone, and each refusal SHALL write one denied audit entry.

#### Scenario: A body with a job ID field
- **WHEN** a discovery job token sends a create with the field `discoveryJob` in the body
- **THEN** the server answers 400, creates no change order, and writes one audit entry with the outcome denied.

### Requirement: discovery-job-id-service-check

The change order service SHALL read the job ID only from the authenticated principal; its input type SHALL have no job ID field. The service SHALL read the stored job by the job ID of the principal and SHALL refuse with `changeorder.ErrInvalid` when the job does not exist, is not of the kind discovery, is not running, is in another namespace than the path, or already has a change order. Each refusal SHALL write one denied audit entry.

#### Scenario: The job of the token is not a running discovery job of the namespace
- **WHEN** a create reaches the change order service with no handler check, and the job of the token does not exist, is not of the kind discovery, is not running, is in another namespace than the path, or already has a change order
- **THEN** the service refuses it with `changeorder.ErrInvalid`, stores nothing, and writes one audit entry with the outcome denied.

### Requirement: discovery-job-kind-from-store

The handler and the service SHALL read the job kind from the stored job, never from a claim in the request, and SHALL refuse a read error or an unknown kind. Each layer SHALL refuse alone, and each refusal SHALL write one denied audit entry.

#### Scenario: The handler cannot read the job of the token
- **WHEN** a discovery job token sends a create, and the handler's read of the job of the token fails or returns an unknown kind, with no service check
- **THEN** the server answers 400 with `changeorder.invalid`, creates no change order, and writes one audit entry with the outcome denied.

#### Scenario: The stored job cannot be read
- **WHEN** a create reaches the change order service, and the read of the job of the token fails or returns an unknown kind
- **THEN** the service refuses it with `changeorder.ErrInvalid`, stores nothing, and writes one audit entry with the outcome denied.

### Requirement: discovery-fields-only-from-discovery-token

Only a discovery job token SHALL send `discoveredUnits` or `edges` in a create. A discovery job token SHALL NOT send a plain `units` list with no `discoveredUnits`. The handler SHALL refuse them from any other caller with 400 and `changeorder.invalid`, and the change order service SHALL refuse them with `changeorder.ErrInvalid`. Each layer SHALL refuse alone, and each refusal SHALL write one denied audit entry.

#### Scenario: A person sends discovered units
- **WHEN** a person session sends a create with `discoveredUnits` and `edges`
- **THEN** the server answers 400 with `changeorder.invalid`, creates no change order, and writes one audit entry with the outcome denied.

#### Scenario: A unit job token sends edges
- **WHEN** the token of a unit job sends a create with `edges`
- **THEN** the server answers 400 with `changeorder.invalid`, creates no change order, and writes one audit entry with the outcome denied.

#### Scenario: A discovery job token sends plain units
- **WHEN** a discovery job token sends a create with `units` and no `discoveredUnits`
- **THEN** the server answers 400 with `changeorder.invalid`, creates no change order, and writes one audit entry with the outcome denied.

#### Scenario: The service gets plain units from a discovery token
- **WHEN** a create with a plain `units` list from a discovery job token reaches the change order service with no handler check
- **THEN** the service refuses it with `changeorder.ErrInvalid`, stores nothing, and writes one audit entry with the outcome denied.

#### Scenario: The service gets discovery fields from a person
- **WHEN** a create with discovered units from a person reaches the change order service with no handler check
- **THEN** the service refuses it with `changeorder.ErrInvalid`, stores nothing, and writes one audit entry with the outcome denied.

### Requirement: discovery-profile

Only a discovery start SHALL send a profile in the start body. The server SHALL refuse a profile on a unit start, a profile ID that is not valid, and a profile that does not exist in the namespace of the job. The starter SHALL hold `profile:open` on the namespace of the job. Each layer SHALL refuse alone, and each refusal SHALL write one denied audit entry.

#### Scenario: A unit start with a profile
- **WHEN** a start request of the kind `unit` names a profile
- **THEN** the server answers 422 with `job.invalid`, starts no job and writes an audit entry with the outcome denied.

#### Scenario: A profile of another namespace
- **WHEN** a discovery start names a profile that exists only in another namespace
- **THEN** the server answers 422 with `job.invalid`, starts no job and writes an audit entry with the outcome denied.

#### Scenario: A starter without profile:open
- **WHEN** a principal with `namespace:start-run-all` and without `profile:open` on the namespace starts a discovery job
- **THEN** the server answers 403 with `access.denied`, starts no job and writes an audit entry with the outcome denied.

### Requirement: discovery-assignment-kind

The assignment of a discovery phase SHALL carry the kind `discovery`, no unit and the assignment version 2. The assignment of a unit phase SHALL keep version 1. A runner that reads only version 1 SHALL NOT claim a discovery phase. The launcher SHALL refuse an unknown kind, a discovery assignment with a unit, and a unit assignment with no unit.

#### Scenario: An old runner
- **WHEN** a runner that reads assignment version 1 polls a pool with a queued discovery phase
- **THEN** the claim does not give it the discovery phase.

#### Scenario: No compatibility path for assignment version 1
- **WHEN** the server makes the assignment of a discovery phase
- **THEN** the assignment carries version 2 and the kind `discovery`, and the server makes no version 1 copy of it and has no converter from version 1.

#### Scenario: A discovery assignment with a unit
- **WHEN** the launcher gets an assignment with the kind `discovery` and a unit
- **THEN** the launcher runs no step, and the phase ends `failed`.
