## ADDED Requirements

### Requirement: Propose on Pulumi job start

When a Pulumi job starts, the server SHALL evaluate change.propose before the plan phase and name the fact schema version in the decision record.

#### Scenario: Enforced deny stops the job
- **WHEN** a gate in enforce mode denies change.propose at the start of a Pulumi job
- **THEN** the job does not start the plan phase and the record holds result deny

#### Scenario: Evaluate mode records only
- **WHEN** a gate in evaluate mode matches change.propose
- **THEN** the job starts and the record holds the outcome

### Requirement: Planned after Pulumi preview

When a Pulumi preview stores its plan, the server SHALL evaluate change.planned with fact schema change.planned/1.0.

#### Scenario: Enforced deny stops without wait
- **WHEN** a gate in enforce mode denies change.planned
- **THEN** the job ends refused with no approval wait

#### Scenario: New requirement waits
- **WHEN** a gate adds an approval requirement at change.planned
- **THEN** the change returns to approval wait

### Requirement: Apply before Pulumi update

When a Pulumi job reaches the update phase, the server SHALL evaluate change.apply with the facts of that moment.

#### Scenario: New deny at apply
- **WHEN** a gate denies change.apply after an allowed plan
- **THEN** the update phase does not dispatch

### Requirement: State write at update create

When a client creates a Pulumi update, refresh or destroy through the Pulumi Cloud-compatible API, the server SHALL evaluate state.write before the create. The operation kind SHALL be `apply` for an update, `refresh` for a refresh and `destroy` for a destroy. A preview and a create with the option `dryRun` write no state, so the server SHALL evaluate no state.write for them and SHALL refuse each save of state of such an update.

#### Scenario: Enforced deny at create
- **WHEN** a gate in enforce mode denies state.write at the update create with an access-token credential
- **THEN** the server answers 403 with code and message, creates no update and writes a denied audit entry, and the message names the decision record

#### Scenario: Person access-token evaluates state.write
- **WHEN** a person creates an update, a refresh or a destroy with an access-token credential
- **THEN** the server evaluates state.write once and the record holds the operation kind `apply`, `refresh` or `destroy`

#### Scenario: Evaluate mode at create records only
- **WHEN** a gate in evaluate mode matches the create of an update
- **THEN** the server creates the update and the record holds the matched gate

#### Scenario: Approval outcome or engine error refuses the create
- **WHEN** a gate in enforce mode gives an approval outcome or ends in error at the create of an update
- **THEN** the server answers 403 and creates no update

#### Scenario: Job model decides first for a job token
- **WHEN** a runner creates an update with the job token of a phase that did not pass the apply decision
- **THEN** the job model refuses the create, no gate runs and the server writes no decision record

#### Scenario: Gates hold for a job token that the job model allows
- **WHEN** a runner creates the update of its own job with the job token of a phase that passed the apply decision
- **THEN** the server evaluates the gates of state.write and writes a decision record, and a deny gate refuses the create

#### Scenario: Job token of a plan phase starts an update
- **WHEN** a runner starts an update, a refresh or a destroy of any principal with the job token of a phase that did not pass the apply decision
- **THEN** the server answers 403, starts nothing, gives no lease and writes a denied audit entry

#### Scenario: Job token of an apply phase starts an update
- **WHEN** a runner starts an update, a refresh or a destroy with the job token of a phase that passed the apply decision
- **THEN** the gates of state.write decide about the stored kind, the server writes a decision record for the start, and a deny gives no lease

#### Scenario: Preview and dry run meet no gate and save no state
- **WHEN** a client creates a preview, or an update, a refresh or a destroy with the option `dryRun`
- **THEN** the server evaluates no state.write and writes no record, and it refuses each checkpoint, checkpoint delta and journal batch of that update

#### Scenario: Unknown kind is refused
- **WHEN** the create carries an update kind that the server does not know
- **THEN** the server answers 403, creates no update and writes a denied audit entry

#### Scenario: Stack import keeps its own kind
- **WHEN** a person runs a stack import
- **THEN** the server evaluates state.write with the operation kind `state-import` and writes no record with the kind `apply`
