## ADDED Requirements

### Requirement: State facts from both states

When a tool-neutral operation holds the old and the new state, the server SHALL fill state.resources from the new state and state.removed from the removed resources.

#### Scenario: Update with removals
- **WHEN** an operation holds the old and the new state
- **THEN** the facts hold state.available true, state.resources and state.removed

### Requirement: Client-encrypted body

When the state body is client-encrypted, the server SHALL continue the write with state.available false and the reason recorded.

#### Scenario: Encrypted body
- **WHEN** the state body is client-encrypted
- **THEN** the facts hold state.available false with the reason and the write continues

### Requirement: Too many resources

When the server cannot compare two states because one holds more than 100000 instances, the server SHALL refuse the write with the code `gate.limit`. It SHALL NOT give a gate a count that is cut off.

#### Scenario: Above the limit
- **WHEN** a comparison meets more than 100000 instances
- **THEN** the server refuses the write and no gate reads a wrong count

### Requirement: Allow record

When a state.write evaluation allows the operation, the server SHALL write the allow record in the same transaction as the step.

#### Scenario: Allowed write
- **WHEN** the evaluation allows the operation
- **THEN** the step commits with its record and the audit entry names the record ID

#### Scenario: Fence lost
- **WHEN** the store loses the fence before commit
- **THEN** no record claims the step committed

### Requirement: Refusal record

When a state.write evaluation refuses the operation, the server SHALL write the record in its own transaction.

#### Scenario: Denied write
- **WHEN** the evaluation denies the operation
- **THEN** the refusal record commits and the error names the record ID

#### Scenario: Store down
- **WHEN** the refusal record cannot commit
- **THEN** the server refuses the write in the error shape of the called API, and no state changes
- **AND** the answer is 503 with a retry time when the namespace store is not available, and has the code gate.unavailable for any other cause, where that shape has a code

### Requirement: Fixed controls

When the server evaluates state.write, the server SHALL list the workspace lock, manual lock, freeze, override switch and safe delete states in the record.

#### Scenario: Write that the locks allow
- **WHEN** a write with the lock of its own run reaches the gates
- **THEN** the record lists each fixed control state

#### Scenario: Write that a lock refuses
- **WHEN** a lock of another holder refuses the write before the gates
- **THEN** the server answers the conflict of the lock and writes no decision record, because no gate decided

### Requirement: Approval defaults do not cover a direct write

An approval default SHALL NOT apply at state.write, because a CLI cannot wait for an approval. The API answer of an approval default and the documentation SHALL say so, and SHALL name the gate at state.write that covers a direct write.

#### Scenario: Read of an approval default
- **WHEN** a person reads or saves an approval default
- **THEN** the answer says that the default does not cover a direct write from a CLI and names the decision point state.write as the control for it

#### Scenario: Direct write under an approval default
- **WHEN** a person writes state from a CLI in a scope with an approval default and no gate at state.write
- **THEN** the write goes on, and its record has no requirement

### Requirement: Limits on every route

When any route asks for an action on a unit, namespace, collection or installation object, the server SHALL evaluate the access limits before the call proceeds.

#### Scenario: Limit on namespace
- **WHEN** a limit refuses a call on a namespace
- **THEN** the call returns 403 gate.limited

#### Scenario: Every route
- **WHEN** a limit of the installation forbids everything, and a caller with every grant calls a route that checks a grant
- **THEN** the server asks for the limits as often as the grants allow an action, and refuses the call

#### Scenario: The limits cannot be read
- **WHEN** the server cannot read the access limits
- **THEN** the call is refused, also when no limit exists

### Requirement: Principals that a limit cannot name

When an access limit covers the object of a call, and the policies have no name for the kind of the principal or of its credential, the server SHALL refuse the call, SHALL name each limit in the answer, and SHALL write a decision record with each limit in error.

#### Scenario: Agent under a limit
- **WHEN** an agent or an automatic start calls for a unit that a limit covers
- **THEN** the call returns 403 gate.limit-principal, and the record names the limit

#### Scenario: Agent under no limit
- **WHEN** no limit covers the object
- **THEN** the grants alone decide

### Requirement: No limit locks out the gate configuration

When a caller saves an access limit of the installation or of a namespace, the server SHALL refuse the limit with `gate.invalid` and store nothing when no person with a sign-in of the last 5 minutes could still manage the gates of that scope. The server SHALL decide this with the engine, the stored limits and the persons who hold the action through a stored grant. A break-glass account and a temporary administrator SHALL NOT count. The write SHALL fail with a conflict when the other limits changed after the check. When the server cannot decide, it SHALL store nothing.

#### Scenario: Limit with no exception
- **WHEN** a caller saves `forbid (principal, action, resource);` at the installation or at a namespace
- **THEN** the save answers 422 `gate.invalid` and stores nothing

#### Scenario: Exception that no administrator meets
- **WHEN** a limit excepts a group that holds no person with the manage action
- **THEN** the save answers 422 `gate.invalid` and stores nothing

#### Scenario: Exception that an administrator meets
- **WHEN** a limit excepts a group that holds a person with the manage action
- **THEN** the server stores the limit

#### Scenario: Limit on the age of the sign-in
- **WHEN** a limit refuses every sign-in that is older than one second
- **THEN** the save answers 422 `gate.invalid` and stores nothing

#### Scenario: Limit on the age of the sign-in with only an access token
- **WHEN** the bootstrap administrator saves a limit that needs a recent sign-in, and no person holds the manage action
- **THEN** the save answers 422 `gate.invalid` and stores nothing

#### Scenario: Two saves at the same time
- **WHEN** two callers save two limits that together leave no person, and neither save saw the other
- **THEN** one save stores its limit and the other one answers 409 `gate.version-conflict`

#### Scenario: Only a temporary administrator
- **WHEN** a temporary administrator saves a limit and no other person holds the manage action
- **THEN** the save answers 422 `gate.invalid` and stores nothing

#### Scenario: Narrow limit that names the installation action
- **WHEN** a limit of a namespace, a collection or a unit names `installation:manage-gates`
- **THEN** the save answers 422 `gate.invalid` and stores nothing

### Requirement: Break-glass

While a break-glass session calls a route, the server SHALL skip the access limits and hold the gates.

#### Scenario: Break-glass call
- **WHEN** a break-glass session calls a route
- **THEN** access limits are skipped and gates hold
