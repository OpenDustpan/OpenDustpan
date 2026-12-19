## ADDED Requirements

### Requirement: startJob plan-only job

When a principal with only the planner role starts a job with operation plan, the server SHALL create the job.

#### Scenario: Planner starts plan
- **WHEN** a principal with only the planner role starts a job with operation plan
- **THEN** the server creates the plan job and queues it for a runner.

### Requirement: startJob refuse apply and destroy

When a principal with only the planner role starts a job with operation apply or operation destroy, the server SHALL answer 403 and create no job.

#### Scenario: Planner starts apply
- **WHEN** a principal with only the planner role starts a job with operation apply
- **THEN** the server answers 403 and creates no job.

#### Scenario: Planner starts destroy
- **WHEN** a principal with only the planner role starts a job with operation destroy
- **THEN** the server answers 403 and creates no job.

#### Scenario: Planner approves
- **WHEN** a principal with only the planner role approves a job
- **THEN** the server answers 403 and records no approval.

#### Scenario: Planner reads secrets
- **WHEN** a principal with only the planner role reads a secret value through the secrets API
- **THEN** the server answers 403 and returns no secret value.

#### Scenario: Cross-namespace start
- **WHEN** a planner of one namespace starts a plan job in another namespace
- **THEN** the server answers 403 and creates no job.

### Requirement: Refusal shape

When the server refuses a planner apply or destroy job, the server SHALL answer error code access.denied with text that names the missing action and the action that allows it.

#### Scenario: Apply refusal body
- **WHEN** the server refuses a planner apply job
- **THEN** the body carries error code access.denied and names the missing action and the action that allows the apply.

### Requirement: Secrets of a plan job only from trusted code

This requirement is an opt-in setting (ADR 353 decisions 1, 2 and 6). With the setting off, which is the default, a plan job gets the secrets of its unit as on main, and the API shows the effective value and the place that set it. With the setting on, the job token of a plan job SHALL get `unit:decrypt` and an unmasked read of the state of its own unit only when the principal that started the job has `unit:read-secrets` on the unit, or when the server resolved the commit of the job at the start from the head of a branch that the source policy of the namespace lists in `protectedBranches` (ADR 213 decision 2). A commit that the start request names by its hash SHALL never pass, and a file set SHALL never pass. A trusted source also needs the repository ID, no force push since the last approved apply and the branch rules that the server read from the Git host; when the Git host cannot report them, the source SHALL be untrusted (ADR 353 decision 4, item 1). Else the plan SHALL run with masked secrets and no decrypt, and a plan that needs a secret SHALL fail with `job.ErrSecretsWithheld`. The server SHALL check the condition at each decrypt and at each unmasked read of the state.

The earlier text of this requirement read branch protection for a commit hash in the request. ADR 213 decision 2 forbids that ("A commit that the start request names by its hash never passes"), so this text replaces it.

#### Scenario: The default keeps the behavior of main
- **WHEN** no scope of the unit turns the setting on, and a planner starts a plan job
- **THEN** the job gets the secrets of its unit as on main, and the API shows the setting as off with the place that set the value.

#### Scenario: A pinned hash stays masked
- **WHEN** the setting is on and a planner starts a plan job that names a commit by its hash
- **THEN** the job token gets no decrypt and no unmasked state read, and a plan that needs a secret fails with `job.ErrSecretsWithheld`.

#### Scenario: The head of a protected branch opens secrets
- **WHEN** the setting is on, a planner starts a plan job, the server resolves the commit from the head of a branch in `protectedBranches`, and the Git host reports its branch rules
- **THEN** the job token gets `unit:decrypt` and the unmasked state read of its own unit.

#### Scenario: An unreadable source stays masked
- **WHEN** the setting is on and the server cannot read the source policy, or the Git host cannot report its branch rules
- **THEN** the job token gets no decrypt and no unmasked state read.

#### Scenario: A grant to read secrets opens secrets
- **WHEN** the setting is on and the starter of a plan job holds `unit:read-secrets` on the unit at the decrypt
- **THEN** the job token gets `unit:decrypt` for that unit.

### Requirement: readPlan masked plan

When a holder of job:read-plans reads the plan output of a finished plan job, the server SHALL answer the masked plan with no secret value.

#### Scenario: Planner reads finished plan
- **WHEN** a holder of job:read-plans reads the plan output of a finished plan job
- **THEN** the server answers the masked plan with no secret value.

#### Scenario: Grant removed after queue
- **WHEN** the planner grant is removed after the plan job is queued
- **THEN** later plan reads give 403 and the queued job stays queued.

### Requirement: Author change order

Where the planner role is granted, the server SHALL give the holder changeorder:author through a stored grant.

#### Scenario: Planner authors change order
- **WHEN** a principal with only the planner role creates a change order
- **THEN** the server allows the create through the stored planner grant.

### Requirement: Audit in same transaction

When the server decides a planner job start, the server SHALL write the audit entry in the same store transaction as the queue insert.

#### Scenario: Start writes audit
- **WHEN** the server decides a planner job start
- **THEN** the audit entry names the starter, the operation and the decision in the same transaction.

### Requirement: Refuse unknown operation

When a principal starts a job with an unknown operation, the server SHALL answer 400 and create no job.

#### Scenario: Unknown operation
- **WHEN** a principal starts a job with an unknown operation
- **THEN** the server answers 400 and creates no job.
