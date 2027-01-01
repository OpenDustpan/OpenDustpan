# gate-state-write Specification

## Purpose
This capability covers the rules that the server applies when a job token reaches the state.write action. It covers the refusal of a write outside the lock or lease of the plan, the evaluation of the gates with the claim of the token, the refusal of a claim that does not resolve, the fresh resolution of the claim for each call, the decision record of each allowed write, and the same rule for an unlocked write.

## Requirements

### Requirement: Out-of-phase rule

When a job token reaches state.write, the server SHALL refuse any write outside the lock or lease of its plan unless the phase passed change.apply and the unit belongs to the job.

#### Scenario: Plan-phase body refused
- **WHEN** a job token of a phase that did not pass change.apply writes a state body
- **THEN** the server refuses the write with identity.ErrDenied

#### Scenario: Plan-phase lock allowed
- **WHEN** such a token writes only the lock or lease of its plan
- **THEN** the server allows the write when the gates allow

#### Scenario: Cross-unit refused
- **WHEN** a job token writes a unit outside its job
- **THEN** the server refuses the write with identity.ErrDenied

### Requirement: Evaluate with job claim

When a job token reaches state.write, the server SHALL evaluate the gates with the JobClaim of that token.

#### Scenario: Evaluation sees claim
- **WHEN** a job token makes a state.write call
- **THEN** GuardStateWrite evaluates with the job, the phase and PassedApply of that token

### Requirement: Unresolvable claim

If the claim of a job token does not resolve, then the server SHALL refuse the write with identity.ErrDenied.

#### Scenario: Cancelled job
- **WHEN** the job of a token is cancelled before the write
- **THEN** the server refuses the write and changes no job record

### Requirement: Fresh claim

When a job makes a state.write call, the server SHALL resolve its JobClaim again for that call.

#### Scenario: Phase passes between writes
- **WHEN** the phase passes change.apply between two writes
- **THEN** the second write uses a newly resolved claim

### Requirement: Deny gates first

When the job model allows a write with a job token, the server SHALL apply the gates of state.write to the write and SHALL write a decision record for it.

#### Scenario: Deny gate on cancel
- **WHEN** a deny gate refuses a Pulumi update cancel
- **THEN** the server refuses it even for the own lock of the token

#### Scenario: Deny gate on an allowed apply write
- **WHEN** a deny gate matches the unit and a token of a phase that passed change.apply writes that unit of its job
- **THEN** the server refuses the write and writes a decision record that names the gate

#### Scenario: Job model refuses first
- **WHEN** a token of a plan phase writes a unit outside its job and no gate matches
- **THEN** the server refuses the write with identity.ErrDenied and runs no gate

### Requirement: Unlocked-write rule

When a job token makes an unlocked-write, the server SHALL apply the same job-token rule.

#### Scenario: Plan-phase unlocked-write
- **WHEN** a token of a phase that did not pass change.apply makes an unlocked-write
- **THEN** the server refuses the write with identity.ErrDenied

### Requirement: An unlocked write of the HTTP backend fills the state facts

With the gates on, the server SHALL read the body of a state version with no lock on the HTTP backend, within its bounds, and give the gates `state.available`, `state.resources` and `state.removed` from the current state and the body. It SHALL write only if the current version is still the one that the gates read. A read that fails SHALL refuse the write.

#### Scenario: A push that removes a guarded resource
- **WHEN** a gate denies `context.state.available && context.state.removed.contains("terraform_data.gone")` and a client pushes with no lock a state without that resource
- **THEN** the server refuses the write with 403 and the state does not change

#### Scenario: A push that keeps the resource
- **WHEN** the client pushes with no lock a state that keeps the resource
- **THEN** the write goes on

#### Scenario: A state over a bound
- **WHEN** the body is above the bound of one state version, or the state nests deeper than 100, or holds more than 100000 instances
- **THEN** the server refuses the write with the code `gate.limit` and writes nothing

#### Scenario: Another version became current
- **WHEN** another version becomes current after the gates read the state
- **THEN** the store refuses the write and keeps no pending version

### Requirement: A Pulumi import and a Pulumi restore fill the state facts

With the gates on, the server SHALL read the current state and the new state of a Pulumi stack import and of a Pulumi restore, within its bounds, and give the gates `state.available`, `state.resources` and `state.removed`. It SHALL write only over the state that the gates read. A read that fails SHALL refuse the write with a denied audit entry. A server whose memory budget is full now SHALL answer 503 and write no entry, because the client can send the same write again.

#### Scenario: An import that removes a guarded resource
- **WHEN** a gate denies `context.state.available && context.state.removed.contains("<URN>")` and a client imports a state without that resource
- **THEN** the server refuses the import with 403 and the state does not change

#### Scenario: An import that keeps the resource
- **WHEN** the client imports a state that keeps the resource
- **THEN** the import goes on

#### Scenario: A restore that removes a guarded resource
- **WHEN** such a gate holds for the operation `rollback` and a client restores a version without that resource
- **THEN** the server refuses the restore with 403 and the state does not change

#### Scenario: A resource that waits for its delete
- **WHEN** the new state holds only a resource that waits for its delete for a URN of which the current state holds a live one
- **THEN** `state.removed` holds that URN

#### Scenario: A state over a bound
- **WHEN** the new state or the current state nests deeper than 100, or holds more than 100000 resources
- **THEN** the server refuses the write with the code `gate.limit`

#### Scenario: A state whose resources are ambiguous
- **WHEN** a state holds the member `resources` two times
- **THEN** the server refuses the write with the code `gate.unavailable`, and no gate sees a fact

#### Scenario: A body that does not arrive in time
- **WHEN** the body of an import arrives too slowly for the shared body budget
- **THEN** the server answers 503 with `Retry-After` and writes no audit entry

#### Scenario: Another update saved a state
- **WHEN** another update saves a state after the gates read the current one
- **THEN** the store refuses the write with 409 and keeps the other state

#### Scenario: The gates are off
- **WHEN** the server runs with the gates off
- **THEN** an import and a restore read no state for the gates
