## ADDED Requirements

### Requirement: No agent fact without proof

The server SHALL set context.principal.kind to agent only for a caller whose credential proves the agent and the person that it acts for. Until such a credential exists, the server SHALL refuse a caller of the kind agent before it evaluates a gate.

#### Scenario: Agent with no proof
- **WHEN** the stored principal of a caller has the kind agent
- **THEN** the server refuses the call, and no gate sees the caller as a person or a service

#### Scenario: Agent with proof
- **WHEN** the credential proves the agent and the person of its session or of its approval
- **THEN** the server checks the action once for the person and once for the agent, both must pass, and the gates see the kind agent

### Requirement: Fail closed on unknown kind

If the principal kind is unknown, then the server SHALL deny the state.write call with the error code gate.denied.

#### Scenario: Unknown kind denied
- **WHEN** principalSubjects.Subject sees a kind value outside person, service, workload and agent
- **THEN** the server denies the state.write call with the error code gate.denied and never treats the caller as person

### Requirement: Keep other kinds unchanged

When the caller holds kind person, service or workload, the server SHALL map it to the same gate fact as on main.

#### Scenario: Person service workload mapping
- **WHEN** a principal of kind person, service or workload makes a state.write call
- **THEN** person maps to person and service and workload map to service

### Requirement: Read kind at time of call

When a state.write call arrives, the server SHALL read the stored principal kind and its enabled state at the time of the call.

#### Scenario: Disabled agent denied
- **WHEN** a disabled, deleted or revoked agent principal makes a state.write call
- **THEN** the server denies the state.write call and writes an audit entry with the actor and the reason

#### Scenario: Token uses current kind
- **WHEN** an access token caller makes a state.write call after the stored kind changed
- **THEN** the server evaluates the current stored kind, not the kind at token issue

### Requirement: Baseline allows the agent value

Where the schema baseline checks the principal kind, the server SHALL allow the value agent with no numbered migration.

#### Scenario: Existing agent gate starts to match
- **WHEN** a stored gate tests context.principal.kind == agent, and the first credential for an agent exists
- **THEN** a proven agent matches context.principal.kind == agent and a person caller does not

### Requirement: Same kind at other decision points

When a proven agent reaches an access limit or the change.propose decision point, the server SHALL use kind agent.

#### Scenario: Access limit sees agent
- **WHEN** a proven agent reaches an access limit or the change.propose decision point
- **THEN** the access-limit evaluation and the change.propose decision see kind agent for the same caller

### Requirement: Denial shape and audit

When the server refuses a state write because it cannot give the subject of the caller, the server SHALL write exactly one audit entry with the actor and a fixed reason that differs from the reason of a gate denial, and answer in the shape of the called API. The answer SHALL NOT name the stored kind.

#### Scenario: Refused subject is audited
- **WHEN** a caller has an unknown kind, the kind agent, or a disabled principal
- **THEN** the audit log has one entry with the outcome denied and the reason, and the answer has the error shape of the called API

