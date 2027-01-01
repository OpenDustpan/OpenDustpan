## ADDED Requirements

### Requirement: A job fixes its profiles at start
The server SHALL store in the job each attached profile and each profile that it reads, by stable ID and revision. A later change of an attachment, a tag or a profile MUST NOT change the job, except a retraction of a revision that it fixed, which stops the next open.

#### Scenario: New revision after the start
- **WHEN** a person saves a new revision after a job started
- **THEN** each phase of that job reads the old revision
- **AND** the next job reads the new revision

#### Scenario: Detach during a job
- **WHEN** a person detaches the profile, or re-authorizes the attachment, after a job started
- **THEN** the job keeps its profile and the authority that it fixed
- **AND** the next job uses the new state

#### Scenario: Import with a tag that moves
- **WHEN** an attached profile imports `aws/prod@stable` and the tag moves after the start
- **THEN** each phase of the job reads the revision that the tag named at the start

#### Scenario: Import that was made again
- **WHEN** the name of an import now belongs to another profile than at the save
- **THEN** the start fails and names the reference
- **AND** no job exists

### Requirement: Attachments merge as imports do
The server SHALL merge the values and the exports of the attached profiles in merge order, each computed in the tree of its own profile. A narrower attachment MUST NOT replace or remove a final value of a wider one.

#### Scenario: Same variable in two attachments
- **WHEN** the namespace and the unit attach profiles that both export the variable `REGION`
- **THEN** the tool gets the value of the unit

#### Scenario: Final value
- **WHEN** the profile of the unit replaces a final value of the profile of the namespace
- **THEN** the start fails with `profile.final` and names the path and both profiles

#### Scenario: One profile on two paths
- **WHEN** the namespace attaches a profile with a final value, and the profile of the unit imports the same revision of it
- **THEN** the job starts

#### Scenario: One variable from two files
- **WHEN** two attached profiles export files with different names and one variable
- **THEN** the start fails and names the variable and both files

#### Scenario: Import that is not merged
- **WHEN** an attached profile has an import with `merge: false`
- **THEN** the start fails with `profile.reference` and names the import

### Requirement: Another repository opens no profile
The server SHALL refuse the start of a job whose unit has an attachment and whose connection or repository is not that of the settings of the unit, with `job.secrets-withheld`. The server SHALL compare the stable ID of the connection and the exact path of the repository. It SHALL do the same check again at each open of a profile for the job. Each refusal MUST name the setting that differs and write an audit entry with the outcome denied.

#### Scenario: Location in another repository
- **WHEN** a caller starts a plan with a `location` in another repository, on a branch with the name of a protected branch
- **THEN** the server answers 409 `job.secrets-withheld` and names the setting `repository`
- **AND** no job exists

#### Scenario: Settings that change after the start
- **WHEN** the settings of the unit name another repository after the start of a job, and a tool step of the job asks for its profile
- **THEN** the step gets no value and no job token, and the job log names the setting `repository`
- **AND** an audit entry holds the refusal

### Requirement: A change of the location of a covered unit needs the profile actions
The server SHALL refuse a write of the settings of a unit that changes its effective connection or its repository, when a profile covers the unit and the caller lacks `profile:attach` or `profile:open` on a profile that covers it, with 403 and a denied audit entry. A covered unit with no repository SHALL take its first one only from a caller with these actions. For the profile of an attachment on the collection of the unit, `collection:create-unit` on that collection SHALL also be enough. The server SHALL store an approved location only with an approval, SHALL show it in the settings API and in the audit entry, and SHALL refuse a job, at the start and at each open, whose location is not the stored one or whose unit has none, with `job.secrets-withheld`.

#### Scenario: Location changed with unit:manage alone
- **WHEN** a caller with `unit:manage` and no action on the profile sets another repository in the settings of a covered unit
- **THEN** the server answers 403, the settings do not change, and the audit log has a denied entry

#### Scenario: Unit covered through its collection
- **WHEN** the same caller changes the repository of a unit whose collection has the attachment
- **THEN** the server answers 403

#### Scenario: First repository of an attached unit
- **WHEN** a caller with `unit:manage` and no other action sets the first repository of a unit that has an attachment
- **THEN** the server answers 403

#### Scenario: Write with no approval
- **WHEN** a location is in the settings of a covered unit with no approval, for example after a restore
- **THEN** the server answers 409 `job.secrets-withheld` to a start

#### Scenario: Default connection changed
- **WHEN** the default connection of the namespace changes, and a person starts a plan of a covered unit that uses the default connection
- **THEN** the server answers 409 `job.secrets-withheld`, and the message says who can save the settings again

### Requirement: An unprotected ref opens no profile
The server SHALL refuse the start of a job whose unit has an attachment and whose ref is not a protected branch, with `job.secrets-withheld`. A start by commit hash or by file set is not a protected branch. The rule holds for each source kind, and also for another branch of the repository of the unit. The server SHALL check the ref of the stored job against the protected branches of that time again at each open of a profile for the job.

#### Scenario: Plan of a feature branch
- **WHEN** a person starts a plan of a unit with an attachment from a branch that is not protected
- **THEN** the server answers 409 `job.secrets-withheld` and names the ref
- **AND** no job exists

#### Scenario: Branch that loses its protection
- **WHEN** a person removes the branch of a waiting job from the protected branches, and a tool step of the job then asks for its profile
- **THEN** the step gets no value and no job token, and an audit entry holds the refusal

### Requirement: An enforced gate stops a job open
The server cannot evaluate a gate at `profile.open` yet. Until it can, the server SHALL refuse the start of a job and each open for the job with `job.gate-enforced`, when a gate at `profile.open` that is not in evaluate mode covers the unit: on the installation, its namespace, its collection or the unit. A profile holds no gate of its own yet. The refusal MUST name the gate and write an audit entry with the outcome denied. A gate that the server cannot read MUST count as enforced.

#### Scenario: Gate on the namespace
- **WHEN** the namespace of a unit with an attachment has an enforced gate at `profile.open`, and a person starts a plan
- **THEN** the server answers 403 `job.gate-enforced` and names the gate
- **AND** no job exists

#### Scenario: Gate in evaluate mode
- **WHEN** the gate is in evaluate mode
- **THEN** the job starts

### Requirement: A claim that ends during an open gets no value
The server SHALL take the job of the runner credentials route from the live claim of the job session. It SHALL check the claim and the job again after the open and before it answers. When one of them is not live, the answer MUST hold no value and no job token. This change adds no proxy session route: the job proxy route stays disabled (ADR 484).

#### Scenario: Claim that ends during the open
- **WHEN** the claim of a runner ends after the server opened the profile and before the answer
- **THEN** the credentials request fails with no value and no job token

### Requirement: The attachment authority decides a job open
The server SHALL check at the job start and at each tool step that the authority is active and still holds each action of an attach. A failure MUST fail closed and write an audit entry with the outcome denied.

#### Scenario: Authority loses profile:open during a job
- **WHEN** the authority loses `profile:open` before a tool step
- **THEN** the credentials request fails, the tool does not start and the step names the attachment

#### Scenario: Revision retracted during a job
- **WHEN** a person retracts a revision that a running job fixed
- **THEN** the next credentials request of the job fails and names the profile and the revision

#### Scenario: Audit entry fails
- **WHEN** the server cannot write the audit entry of a job open
- **THEN** the request fails and answers no token and no value

#### Scenario: Expression that does not finish
- **WHEN** an expression of the profile reaches its time limit three times during the open
- **THEN** the credentials request fails with 503 and no value, and the launcher asks again
- **AND** the audit entry has the outcome failure and the reason `unfinished`

#### Scenario: Profiles that need more than 15 seconds
- **WHEN** the profiles of a job take more than 15 s to compute
- **THEN** the server refuses the start or the open with `profile.limit`, and the launcher does not ask again, because the profiles can be too large

### Requirement: The tool step gets the exports of its profiles
The server SHALL answer `exports.files`, `exports.variables` and, for OpenTofu, `exports.opentofu` only to a step of the role `tool` of the live phase. A secret in `exports.variables` and a value marked never store in `exports.opentofu` MUST be refused.

#### Scenario: OpenTofu plan reads its profile
- **WHEN** a plan job of a workspace with an attached profile runs on a runner
- **THEN** OpenTofu reads the variable, the file and the value of the profile

#### Scenario: Variable that changes the tool
- **WHEN** `exports.variables` holds `LD_PRELOAD`, `TF_CLI_ARGS` or `GIT_CONFIG_COUNT`
- **THEN** the start fails and names the variable

#### Scenario: Variable that the step sets
- **WHEN** a custom step sets a variable that the profile exports too
- **THEN** the step fails before its process starts and names the variable

#### Scenario: Hook step
- **WHEN** a step of the role `hook` asks for its credentials
- **THEN** the server refuses the request and the step gets no value of a profile

### Requirement: No tool runs without its profile
The launcher MUST fail a tool step before its program starts when the server does not name each profile revision of the assignment as opened.

#### Scenario: Answer with no profile
- **WHEN** the assignment names a profile, and the answer to the credentials request names none
- **THEN** the step fails before its program starts

### Requirement: The phase of a job decides which secrets it gets
A plan phase SHALL get the static secrets with the access `read`, and an apply phase those with the access `write`. Both SHALL get a secret with no access. The server SHALL NOT decrypt another secret for the job. It SHALL leave out each file that needs one, and the audit entry of the open and the log of the step SHALL name each of them.

The server MUST refuse the start and the open of a job when a variable in `exports.opentofu` needs a secret with an access. An apply takes its variables from the saved plan. So a secret with the access `read` would reach the apply, where no log could hide it, and a secret with the access `write` would never reach it.

#### Scenario: Write secret in a plan
- **WHEN** a plan opens a profile whose `exports.files.token` reads a secret with `$access: write`
- **THEN** the plan gets no file `token`, the audit entry has `exports.files.token` in `withheld`, and the log of the step names it

#### Scenario: Variable of OpenTofu that reads a secret with an access
- **WHEN** a job starts for a workspace whose profile has an `exports.opentofu.token` that reads a secret with `$access: read` or `$access: write`
- **THEN** the start fails, and the error names the export, the secret and its access

#### Scenario: Value that an expression makes from a write secret
- **WHEN** an export of the profile joins a read secret and a write secret
- **THEN** no job gets this export

#### Scenario: Write secret that replaces a value
- **WHEN** the narrower of two attachments replaces an export with a write secret
- **THEN** the plan gets no value for the export, and not the value of the wider attachment

### Requirement: No log holds a secret of a profile
The launcher SHALL mask each secret that feeds a file or a value of the profile before it writes a file or starts the tool. The server MUST refuse an open whose secrets the masker cannot hold or hide.

#### Scenario: Tool prints a secret
- **WHEN** the tool prints a secret of the profile
- **THEN** the job log shows `[masked]` in its place

#### Scenario: Secret inside a file
- **WHEN** a file of the profile holds a secret between other text, and the tool prints one line of the file
- **THEN** the job log shows `[masked]` in place of the secret

#### Scenario: Hook step prints a file of the tool
- **WHEN** a tool step leaves a secret of the profile in a file, and a later hook step of the phase prints the file
- **THEN** the log of the hook step shows `[masked]` in place of the secret

#### Scenario: Restart between the tool step and the hook step
- **WHEN** the launcher restarts after a tool step with a profile, and a hook step is next
- **THEN** the hook step fails before its program starts, and its reason names the restart

#### Scenario: Text that an expression makes from a secret
- **WHEN** the whole result of an expression, or a text in the list or the map that it gives, is the upper case of a secret, and the tool prints it
- **THEN** the job log shows `[masked]` in its place, also when the template puts other text around the expression

#### Scenario: Expression that joins a secret with other text
- **WHEN** an expression joins the upper case of a secret with other text, and the tool prints the whole result
- **THEN** the job log shows `[masked]` in place of the whole result, and the server does not promise to hide a part of it

#### Scenario: Short text that an expression makes from a secret
- **WHEN** an export holds a text of 1 to 3 bytes that an expression makes from a secret
- **THEN** the server refuses the open and names the path of the secret

#### Scenario: Secret below a computed map
- **WHEN** `values.db` is the result of an expression that reads a map with a secret, and `exports.variables` reads `values.db.password`
- **THEN** the start fails with `profile.secret-variable` and names the variable

#### Scenario: Secret of three characters
- **WHEN** a secret of 1 to 3 bytes feeds an export
- **THEN** the open fails and names the path

### Requirement: The plan summary hides the secrets of a profile
Before the launcher uploads the readable plan of a job with a profile, it SHALL set the sensitive mark of OpenTofu on each value that contains a text that the job log hides. It MUST NOT change the plan file. The server then masks these values for a person who cannot reveal secret values.

#### Scenario: Variable with no sensitive mark
- **WHEN** a resource uses a secret of the profile through a variable that is not marked as sensitive
- **THEN** the plan summary shows the value as masked, and still shows that it changes

#### Scenario: Secret inside a longer value, a map or a list
- **WHEN** a value contains the secret, for example a URL with a password, or a map or a list holds it
- **THEN** the plan summary masks the whole value

#### Scenario: Secret in a key of a map
- **WHEN** a key of a map in a value contains the secret
- **THEN** the plan summary masks the whole map

#### Scenario: Secret in the address of a resource
- **WHEN** the address of a resource contains the secret
- **THEN** the plan summary shows `[masked]` in its place

#### Scenario: Reveal of a marked value
- **WHEN** a person who can reveal secret values reveals the plan
- **THEN** the answer shows the value

#### Scenario: Plan that the launcher cannot read
- **WHEN** the launcher cannot read the readable plan completely, or lost the texts in a restart
- **THEN** it uploads no plan, and the phase fails
