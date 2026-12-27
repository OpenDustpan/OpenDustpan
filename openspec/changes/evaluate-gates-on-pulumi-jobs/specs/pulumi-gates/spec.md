## ADDED Requirements

### Requirement: Propose on Pulumi job start

When a Pulumi job starts, the server SHALL evaluate change.propose before the plan phase and name the fact schema version in the decision record.

#### Scenario: Enforced deny stops the job
- **WHEN** a gate in enforce mode denies change.propose at the start of a Pulumi job
- **THEN** the job does not start the plan phase and the record holds result deny

#### Scenario: Evaluate mode records only
- **WHEN** a gate in evaluate mode matches change.propose
- **THEN** the job starts and the record holds the outcome

### Requirement: Evaluation of a planned change

For a job or a change order whose plan is stored, the gate service SHALL evaluate the gates of `change.planned` for each unit of the change, with the fact schema `change.planned/1.0`, and write one decision record before it answers. The answer is the same for each tool.

#### Scenario: Enforced deny refuses
- **WHEN** a gate in enforce mode with the outcome deny matches at change.planned
- **THEN** the service returns a refusal that names the record, and the record holds the result deny

#### Scenario: Evaluate mode records only
- **WHEN** a gate in evaluate mode with the outcome deny matches at change.planned
- **THEN** the service allows the change, and the record holds the match

#### Scenario: Approval outcome gives a requirement
- **WHEN** a gate with an approval outcome matches and no gate denies
- **THEN** the decision has the result awaiting-approval and the requirement of the approval rule, and it is no refusal

#### Scenario: One rule ID with two meanings refuses
- **WHEN** two units of one change match gates whose approval rules have one ID in two scopes
- **THEN** the service refuses the change, because one requirement name cannot stand for two rules

#### Scenario: Engine down in enforce mode refuses
- **WHEN** the policy engine does not answer and a gate in enforce mode with `onError: fail` exists
- **THEN** the service refuses the change with the code for an unavailable engine

#### Scenario: Engine down with onError skip goes on
- **WHEN** the policy engine does not answer and each gate in enforce mode has `onError: skip`
- **THEN** the service allows the change, and the record shows each of these gates with `error` and `skipped`

#### Scenario: No answer about one gate or one unit hides no other answer
- **WHEN** the engine gives no answer about one unit or about the check of one gate, and an enforced deny gate with `onError: skip` matches for another unit or beside that gate
- **THEN** the service refuses the change with the deny, and the record shows the error only where the engine gave no answer

#### Scenario: Other engine error never skips
- **WHEN** the engine gives an error other than no answer, for example for a schema that it cannot use, and a gate in enforce mode has `onError: skip`
- **THEN** the service refuses the change with the code for an unavailable engine

#### Scenario: Lost record refuses
- **WHEN** the decision record cannot be written
- **THEN** the service refuses the change

#### Scenario: One approval rule ID in two scopes of a unit
- **WHEN** a gate names an approval rule, and two scopes of the unit have a rule with that ID, for example after the unit joined a collection
- **THEN** the service refuses the change and never chooses one of the two rules

#### Scenario: Blueprint or profile
- **WHEN** the change uses a blueprint version or a profile, whose gates this version does not read
- **THEN** the service refuses the change with the code for an unavailable engine

#### Scenario: Facts that cannot be built
- **WHEN** the facts of a unit cannot be built, so no gate decides
- **THEN** the service returns a refusal that names a decision record, and the record has the result error, each unit with a cause of a fixed list, no gate and no fact document

#### Scenario: Facts that cannot be built and no record
- **WHEN** the facts of a unit cannot be built, and the store does not take the decision record
- **THEN** the service returns an error that names no record, and the caller refuses the change and writes the refusal to the audit log

#### Scenario: Change that no caller may build
- **WHEN** a caller gives a unit of another namespace, an unknown operation, no subject, a break-glass or path sets of its own
- **THEN** the service refuses the change before it reads the configuration, and writes no record

### Requirement: Facts of a planned change

The gate service SHALL fill the groups principal, source, unit, operation and document itself, and SHALL take each other group from its producer. A producer writes its own group only.

#### Scenario: Producer of a group with a flag fails
- **WHEN** the producer of a group that has the flag `available` returns an error or a value for other path sets
- **THEN** the group has `available` false and no partial value, and the decision has a warning that names the group and the unit and hides the cause

#### Scenario: No producer for a group with a flag
- **WHEN** the server has no producer for a group that has the flag `available`
- **THEN** the group has `available` false, and the decision has no warning for it

#### Scenario: No facts of the change
- **WHEN** the producer of the group change is missing or fails
- **THEN** the service refuses the change, because no flag can say that the value is not known

#### Scenario: Path sets of the unit
- **WHEN** path sets hold for a unit
- **THEN** the path facts have one entry for each of them, the producer gets the same versions as the engine, and the record names each ID and version

#### Scenario: Gate names a path set of a narrower scope
- **WHEN** a gate of a namespace names a path set of one unit
- **THEN** the gate is in error for each unit of the change, also when the stored check of the gate names the engine of this build

#### Scenario: Message with a fact that is not available
- **WHEN** the message of a gate names a fact of a group whose flag `available` is false
- **THEN** the message shows the word unavailable, never the number 0

#### Scenario: Large fact document
- **WHEN** the fact document of a unit is above 256 KiB
- **THEN** the service empties the largest set of strings first until the document fits, names each emptied set in `document.truncated` and in a warning, and keeps the counts and the path facts

### Requirement: Planned after Pulumi preview

When a job stores its plan, the server SHALL evaluate change.planned before the apply phase. This holds for each tool whose jobs run on a runner. A Pulumi job meets it when the server can run Pulumi jobs on a runner.

#### Scenario: Enforced deny stops without wait
- **WHEN** a gate in enforce mode denies change.planned
- **THEN** the job ends refused with no approval wait

#### Scenario: New requirement waits
- **WHEN** a gate adds an approval requirement at change.planned
- **THEN** the change returns to approval wait

#### Scenario: No decision, no apply
- **WHEN** the gates give no decision for the stored plan, for example because no part of the server evaluates them, no decision record exists, or they decide another plan
- **THEN** the job stays queued with the wait `plan-gates`, the audit log gets a denied entry, no apply phase starts, and the server asks the gates again at its next check

#### Scenario: Decision that does not allow
- **WHEN** the decision for the stored plan is a warn, an open approval or an error
- **THEN** the job stays queued with the wait `plan-gates`, the job document names the decision record and its result, and no apply phase starts

#### Scenario: Person starts the apply after a warn
- **WHEN** a person with the start action of the job starts the apply and names the decision record of the warn
- **THEN** the job keeps the person, the time and the decision record, the audit log gets an entry that names them, and the apply phase starts when its approvals are there

#### Scenario: Start that does not count
- **WHEN** a service, an agent, a job token, a CI token or a caller of no known kind asks for the start, or the start names another decision record, or the decision is not a warn
- **THEN** the server refuses the start and the job waits as before

#### Scenario: New plan after a start
- **WHEN** a person started the apply after a warn and the job plans again
- **THEN** the job drops the start, and the gates decide the new plan

#### Scenario: Reader of a job without the right to read gates
- **WHEN** a caller who may read a job and may not read the gates of its namespace reads the job
- **THEN** the answer has the result and the ID of the decision record, and names no gate and no cause

#### Scenario: Gates get a plan once
- **WHEN** the stored plan has the decision warn or awaiting-approval
- **THEN** the server does not ask the gates again for this plan. After an error it asks them again when 10 minutes passed

#### Scenario: Starter of a job
- **WHEN** the starter of the job is deleted or disabled, another principal has its subject now, or the job names no credential of its start
- **THEN** the gates get no change, and the job waits

#### Scenario: One decision for each plan
- **WHEN** the gates allowed the stored plan and the job plans again
- **THEN** the decision goes away with the old plan, and the server asks the gates for the new plan

#### Scenario: Stored apply with no decision
- **WHEN** a job that a restore or another version stored has a dispatched apply phase with no allowing decision for its plan
- **THEN** the claim ends the phase as failed with a denied audit entry, and no runner gets it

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

#### Scenario: Pulumi import has the kind apply
- **WHEN** a person runs `pulumi import`, with any text in the headers and in the environment data of the update
- **THEN** the server evaluates state.write with the operation kind `apply`

#### Scenario: Gate that tests the kind import at state.write
- **WHEN** a person saves a gate at state.write that compares the operation kind with `import`
- **THEN** the server refuses the save and the message names the kind `apply`, and the same condition at change.planned is accepted
