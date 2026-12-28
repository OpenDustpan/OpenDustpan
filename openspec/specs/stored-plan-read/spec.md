# stored-plan-read Specification

## Purpose
A person reads what the stored plan of a job will change, through the jobs API or with the command `opendustpan job plan`. The server masks each value that is sensitive or that it cannot classify, and it shows the plain values only after a separate reveal with an audit entry. The answer names the plan and its hashes, so that an approval binds to the plan that the person read. This capability does not cover the upload of a plan by a runner, the approval itself or the screens of the console.

## Requirements

### Requirement: A person reads a summary of the stored plan
The server SHALL answer a tool-neutral summary of the stored plan of one job to a principal with `job:read` and `job:read-plans` on the unit. Each change that needs attention (a delete, a replacement, a forget, a move, an import and an action that the server does not know) SHALL come before each other change, over all pages. The answer SHALL count what the plan holds and the list does not show.

#### Scenario: Attention first over pages
- **GIVEN** a stored plan with 60 updates and then 1 delete
- **WHEN** a developer reads the first page of 50 changes
- **THEN** the first change is the delete, `needsAttention` is 1 and `nextPageToken` is not empty

#### Scenario: No permission to read plans
- **GIVEN** a principal with `job:read` and without `job:read-plans`
- **WHEN** the principal reads the summary
- **THEN** the server answers 403, writes a denied audit entry and gives no part of the plan

#### Scenario: A job of another namespace
- **WHEN** a principal reads the plan of a job through another namespace
- **THEN** the server answers the 404 of an unknown job

#### Scenario: An action that the server does not know
- **GIVEN** a plan with one action that no kind covers
- **WHEN** a developer reads the summary
- **THEN** the change has the kind `unknown`, needs attention and names the action of the tool

#### Scenario: A tool that says that nothing changes
- **GIVEN** a Pulumi step `same` whose inputs hold a value that is not known
- **WHEN** a developer reads the summary
- **THEN** the change is listed with the kind `unknown`, `toolAction` is `same`, and the value is `unknown`

#### Scenario: An old copy of a resource
- **GIVEN** a plan that deletes an old copy that a failed replacement left behind
- **WHEN** a developer reads the summary
- **THEN** the change has the kind `delete`, and `deposed` holds the key of the copy

### Requirement: The summary shows what the plan leaves open
The server SHALL show each value that the plan leaves unknown as `unknown`, before the other values of its change, and SHALL count them for the change and for the plan before it applies a limit. The answer SHALL say whether the plan holds a part of such a value that the answer does not show. When the server also masks the value, the answer SHALL give the reason of the mask. A null, an empty object or list, a text with an unknown part, a secret that the tool left out of the plan, and a text that the tool writes to mark the kind of a value do not count as such a part.

#### Scenario: A secret that the plan does not hold
- **GIVEN** a Pulumi preview with `[secret]` for one input
- **WHEN** a developer reads the summary
- **THEN** the input is listed as `masked` with the reason `not-stored`, also when both sides have the same text

#### Scenario: More values than the limit
- **GIVEN** a change with 300 known values and 1 unknown value
- **WHEN** a developer reads the summary
- **THEN** the first value is `unknown`, `unknownValues` is 1 and `valuesOmitted` is 101

#### Scenario: A sensitive object with an unknown part
- **GIVEN** a plan with a sensitive object, of which one field has a value and one field is unknown
- **WHEN** a developer reads the summary
- **THEN** the object is `unknown` with the reason `sensitive`, `hiddenPart` is true, and the answer holds no key and no value of the object

#### Scenario: A sensitive value that is unknown in full
- **GIVEN** a plan with a sensitive value that the tool knows only after the apply
- **WHEN** a developer reads the summary
- **THEN** the value is `unknown` with the reason `sensitive`, and `hiddenPart` is missing

#### Scenario: A text that becomes an object with an unknown part
- **GIVEN** a plan that changes a text to an object, of which one field has a value and one field is unknown, and nothing is sensitive
- **WHEN** a developer reads the summary
- **THEN** the new side is `unknown` with no reason, `hiddenPart` is true, and the answer holds no key and no value of the object

### Requirement: The server masks what it cannot clear
The server SHALL mask each value that the tool marks as sensitive and each value that it cannot classify, and SHALL mark each masked value with a reason. A masked value SHALL hold no part of its content.

#### Scenario: A sensitive attribute
- **GIVEN** a plan that changes an attribute that the tool marks as sensitive
- **WHEN** a developer reads the summary
- **THEN** both sides of the path are `masked` with the reason `sensitive`

#### Scenario: Marks that do not fit
- **GIVEN** a plan with no marks, or with marks of another shape than the value
- **WHEN** a developer reads the summary
- **THEN** the value is `masked` with the reason `unclassified`

#### Scenario: An unmarked copy
- **GIVEN** a plan that marks a value at one path and holds the same value at a path with no mark
- **WHEN** a developer reads the summary
- **THEN** both paths are `masked`

#### Scenario: A key of a sensitive map
- **GIVEN** a resource with a sensitive map, and an attribute with no mark that holds the same map
- **WHEN** a developer reads the summary
- **THEN** the summary holds no key and no value of the map

### Requirement: An unmasked read is a recorded reveal
The server SHALL answer unmasked values only to a principal that also has `unit:read-secrets`, and a fresh authentication when the installation asks for one. It SHALL write an audit entry of the kind `reveal` before it answers. When the write fails, it SHALL answer no value.

#### Scenario: Access token
- **GIVEN** an installation with the setting `freshAuthEnabled` on
- **WHEN** a principal with every action calls the reveal with an access token
- **THEN** the server answers 403 with `mfa.fresh-step-required` and writes a failure entry

#### Scenario: The audit write fails
- **WHEN** the audit store refuses the entry
- **THEN** the server answers 500 and no value of the plan

### Requirement: An approval binds to the plan that the person saw
The summary SHALL hold the plan ID, the SHA-256 of both parts and the state version, in the shape that the approval takes.

#### Scenario: Approve what was shown
- **WHEN** a developer sends the `planBinding` of the summary with an approval
- **THEN** the approval binds to that plan

### Requirement: Each plan that cannot be shown has its own error
The server SHALL answer `job.plan-not-available`, `job.plan-redacted`, `job.plan-too-large` and `job.plan-unreadable` for these cases, and SHALL give no part of the plan in the error.

#### Scenario: No plan yet
- **WHEN** a developer reads the summary while the plan phase runs
- **THEN** the server answers 404 with `job.plan-not-available`

#### Scenario: A plan phase that failed
- **GIVEN** a plan phase that stored a plan and then failed
- **WHEN** a developer reads the summary
- **THEN** the server answers 404 with `job.plan-not-available`

#### Scenario: Redacted plan
- **WHEN** a developer reads the summary of a redacted plan
- **THEN** the server answers 410 with `job.plan-redacted`

#### Scenario: A plan of an unknown format
- **GIVEN** a stored plan that is not a plan of its tool, for example a state, or whose tool ended with an error
- **WHEN** a developer reads the summary
- **THEN** the server answers 422 with `job.plan-unreadable` and no count
