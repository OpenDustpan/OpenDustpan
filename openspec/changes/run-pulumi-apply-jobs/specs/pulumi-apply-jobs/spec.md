## ADDED Requirements

### Requirement: The server starts an apply job of a Pulumi stack

When a caller with the start action of an apply starts a job with the operation `apply` for a live Pulumi stack, the server SHALL start a job whose plan phase previews the stack and saves the update plan, and whose apply phase applies that saved plan.

#### Scenario: Apply of a stack
- **WHEN** a person starts an apply job of a live stack with a source and a pool
- **THEN** the answer is 201, and the job has the steps `preview` in the plan phase and `apply-install` and `up` in the apply phase

#### Scenario: Destroy of a stack
- **WHEN** a person starts a job with the operation `destroy` for a stack
- **THEN** the answer is 422 `job.unsupported`, and the server stores no job

#### Scenario: Two parts from one preview
- **WHEN** the step `preview` of an apply job ends with exit code 0 and no error diagnostic
- **THEN** the plan of the phase has the part `plan-display` and the part `plan-apply`, and `plan-apply` has the flag `secret`

#### Scenario: Failed preview
- **WHEN** the step `preview` of an apply job ends with an error diagnostic
- **THEN** the job ends `failed`, the plan phase has no plan, and the job asks for no approval

#### Scenario: The saved plan is applied
- **WHEN** the plan of an apply job is approved and no state of the stack changed
- **THEN** the step `up` runs `pulumi up` with the stored part `plan-apply`, the job ends `succeeded`, and a later preview of the same code shows no change

### Requirement: An apply needs the Pulumi CLI 3.262.0 or newer

The launcher SHALL refuse a Pulumi step that saves an update plan or that changes resources when the Pulumi CLI of the runner is older than 3.262.0 or has a version that the launcher cannot read. The server SHALL refuse the start of a mutating update of a job with such a version.

#### Scenario: Older CLI in the plan phase of an apply job
- **WHEN** a runner with the Pulumi CLI 3.250.0 claims the plan phase of an apply job
- **THEN** the step `preview` starts no preview, the job ends `failed` before an approval, and the reason names 3.250.0 and 3.262.0

#### Scenario: Older CLI in a plan job
- **WHEN** a runner with the Pulumi CLI 3.250.0 claims a plan job of a stack
- **THEN** the preview runs

#### Scenario: Older CLI at the start of an update
- **WHEN** a job token starts a mutating update with the Pulumi CLI 3.250.0
- **THEN** the server refuses the start, the stack has no new update in progress, and the audit log has a denied entry

#### Scenario: Version that cannot be read
- **WHEN** `pulumi version` of the runner writes a text that is not a version
- **THEN** the launcher refuses the step

### Requirement: An apply uses the state that its plan read

The server SHALL refuse the claim of the apply phase and the start of the update of a job when the state version of the stack is not the state version that the stored plan of the job read.

#### Scenario: State changed before the claim
- **WHEN** another update changes the stack after the plan phase and before a runner claims the apply phase
- **THEN** the runner gets no apply phase for that plan

#### Scenario: State changed before the start of the update
- **WHEN** another update changes the stack after the claim of the apply phase
- **THEN** the start of the update of the job is refused, the stack gets no update of the job, and the job ends `failed` with a reason that names the stale plan

#### Scenario: A job start with no plan state
- **WHEN** a caller of the update service starts a mutating update that names a job and gives no state version of a plan
- **THEN** the store refuses the start

### Requirement: An approval records what the plan leaves unknown

When a person approves a Pulumi plan, the server SHALL record each property that the readable part of the plan shows as unknown or as masked, with its resource. If the server cannot read these properties, then the server SHALL refuse the approval.

#### Scenario: Approval of a plan with an unknown property
- **WHEN** a person approves a plan whose readable part shows one unknown property
- **THEN** the approval in the job document has a record with the count 1, the address of the resource and the path of the property

#### Scenario: Masked property
- **WHEN** the readable part shows a property as masked
- **THEN** the record holds the property with the kind `masked`

#### Scenario: Plan that the server cannot read
- **WHEN** the readable part of the plan is missing, redacted, too large or damaged, or its summary leaves values out
- **THEN** the approval is refused with 409 `job.plan-unreadable`, the job keeps its state, and the audit log has a denied entry

#### Scenario: Plan of another tool
- **WHEN** a person approves an OpenTofu plan
- **THEN** the approval has no record, as before this change

### Requirement: A new plan needs a new approval

When a job stores a new plan, each approval of an earlier plan SHALL be void. The job document SHALL name each property that the new plan leaves unknown or masked and that no voided approval saw.

#### Scenario: New unknown property
- **WHEN** an approved plan is replaced by a plan with the same operations and one more unknown property
- **THEN** the job waits for an approval again, and the job document names the resource and the property

#### Scenario: Property that became known
- **WHEN** the new plan knows a property that the approved plan left unknown
- **THEN** the job waits for an approval again, and the job document names no property

#### Scenario: Records that cannot be compared
- **WHEN** a voided approval has a record with entries left out and another digest than the new plan
- **THEN** the job document says that the server cannot compare the records

### Requirement: The job links its update

When the apply phase of a Pulumi job wrote state, the job document SHALL name the update and the resulting state version.

#### Scenario: Succeeded apply
- **WHEN** an apply job of a stack ends `succeeded`
- **THEN** the job document names the ID and the version of the update, and the history of the stack names the job for that update
