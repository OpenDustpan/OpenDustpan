# gate-evaluation Specification

## Purpose
This capability covers how the server evaluates an approval rule at a gate decision. It reads the installation kind once for each evaluation, keeps dev approvers off a production installation, denies a rule that nobody can meet, and denies the evaluation when it cannot read the kind. It stops at the approver rules: ownership rules and approval defaults at the state-write decision point are not part of it.

## Requirements

### Requirement: Resolve approvers before quorum

When the server evaluates an approval rule, the server SHALL resolve its approvers through RuleApprovers with Production read from KindReader.

#### Scenario: Mixed dev and real approvers on production
- **WHEN** evaluation runs on production with a rule that names one dev subject and one real principal
- **THEN** the requirement stays open to the real approver only

#### Scenario: Empty approver list reads as nobody
- **WHEN** evaluation runs with a rule that names no approvers
- **THEN** the decision denies as unmeetable

#### Scenario: Dev installation keeps dev approvers
- **WHEN** evaluation runs on a dev installation with a rule that names dev subjects
- **THEN** the requirement stays open to the named dev approvers

### Requirement: Deny unmeetable

When a requirement is Unmeetable, the server SHALL deny that requirement.

#### Scenario: Unmeetable denies in enforce mode
- **WHEN** evaluation runs in enforce mode with an unmeetable requirement
- **THEN** the decision denies with zero signatures

#### Scenario: Dev-only rule denies
- **WHEN** evaluation runs on production with a rule that names only dev subjects
- **THEN** the decision denies as unmeetable

### Requirement: Ignore dev signatures on production

When Production is true, the server SHALL ignore each signature that CountsAsSignature refuses.

#### Scenario: Dev signature ignored on production
- **WHEN** a signature from a dev subject arrives on production
- **THEN** the signature fills no slot

#### Scenario: Hostile dev spellings refused
- **WHEN** subjects DEV:admin and bare dev are checked on production
- **THEN** DEV:admin fills no slot and bare dev is treated as the plain subject the rule decides

### Requirement: Fail closed on kind error

If KindReader reports an error or an unknown kind, then the server SHALL deny the evaluation.

#### Scenario: Kind read error denies
- **WHEN** KindReader reports an error
- **THEN** the decision denies without counting a signature

#### Scenario: Unknown kind denies
- **WHEN** KindReader reports a value outside dev and production
- **THEN** the decision denies without counting a signature

### Requirement: No gate schema attribute reaches a group

A gate schema and the access schema SHALL NOT have an attribute or a tag of an entity type, or a context field, whose type is `Group`, a set of `Group`, or an entity type with `Group` among its ancestors. A context field SHALL NOT have an entity type. A test SHALL load each schema and fail when one of these types is present, and the failure SHALL name the rule that depends on it: the group check of a policy finds a group only as a group literal.

#### Scenario: Each schema of the engine
- **WHEN** the test builds the schema of each decision point and the access schema
- **THEN** no attribute, tag or context field reaches a group

#### Scenario: A schema field that reaches a group
- **WHEN** a schema gets a context field of type `Group`, or a field of an entity type with a `Group` parent
- **THEN** the test fails and names the schema, the field and the rule

### Requirement: The credential kind of the server
The gates, the access limits and the approval rules SHALL read work that the server starts by itself with the credential kind `server`. A principal with this credential that is not of the kind `service` SHALL be refused. A service principal with this credential that is not a housekeeping principal SHALL meet each access limit of the object.

#### Scenario: Automatic start under a limit for every service
- **WHEN** a limit forbids an action to every service, and the server asks for that action as a run-as service principal
- **THEN** the call is refused with `gate.limited`

#### Scenario: Person with the credential of the server
- **WHEN** a request principal of the kind `person` has the credential `server`
- **THEN** the gates refuse it
