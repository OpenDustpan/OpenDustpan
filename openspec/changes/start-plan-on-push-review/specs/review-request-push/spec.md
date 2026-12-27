## ADDED Requirements

### Requirement: Push starts plans

When a push reaches a review request, the server SHALL start a plan job for each matching unit at the head commit of the push.

#### Scenario: Push starts plan
- **WHEN** a push reaches a review request that targets the repository and branch of the code location of a unit
- **THEN** a plan job starts at the head commit with source kind forge

### Requirement: Paths filter

When the changes of a review request touch no path of the filter of a trigger, the server SHALL start no plan for that trigger.

#### Scenario: Unrelated push
- **WHEN** a review request changes no file under the paths of the trigger
- **THEN** no plan starts

#### Scenario: Later push outside the paths
- **WHEN** a review request changes a file under the paths of the trigger, and its last push changes only another file
- **THEN** a plan starts for the new head

#### Scenario: Unknown changed files
- **WHEN** the server does not have the full list of the changed files, the list has a name that no pattern can name, or the compare with the paths needs more work than its limit
- **THEN** a plan starts, and its reason is `paths-unknown`

#### Scenario: Submodule or symbolic link above the paths
- **WHEN** a review request changes one name that is a directory above the working directory, or above the first wildcard of a path of the trigger
- **THEN** a plan starts

### Requirement: Fork refusal

When a push comes from a fork, the server SHALL refuse the push and write an audit entry.

#### Scenario: Fork push
- **WHEN** a push comes from a fork
- **THEN** no plan starts and an audit entry records the push

### Requirement: No profile for a branch that is not protected

When a plan with the source kind forge runs for a branch that is not protected, the server SHALL open no profile for the plan.

#### Scenario: Forge plan needs a credential
- **WHEN** a push to a branch that is not protected starts a plan that needs a profile credential
- **THEN** the plan fails with job.ErrSecretsWithheld, the error names the setting reviewRequestPlans.profiles and its value none, and no profile opens
- **AND** the error says that the setting is not available yet

#### Scenario: Unreadable branch protection
- **WHEN** the server cannot read the protection of the branch
- **THEN** the server treats the branch as not protected and opens no profile

#### Scenario: Protection removed after the job start
- **WHEN** a forge plan starts on a protected branch, and the protection of the branch is removed before the plan opens a profile
- **THEN** the profile open reads the protection again and opens no profile
- **AND** the plan fails with job.ErrSecretsWithheld
- **AND** the server writes one audit entry with the outcome denied that names the job, the profile and the cause

### Requirement: The ref decides for every source kind

While the setting `reviewRequestPlans.profiles` has the value `none`, the server SHALL open no profile for a plan of any source kind whose ref is not protected, and for a plan that starts by a commit hash or by a file set.

#### Scenario: Unprotected ref with another source kind
- **WHEN** a plan with the source kind api, schedule or trigger runs for a ref that is not protected and needs a profile credential
- **THEN** no profile opens and the plan fails with job.ErrSecretsWithheld
- **AND** the error names the setting reviewRequestPlans.profiles and its value none

#### Scenario: Start by a commit hash
- **WHEN** a plan starts by a commit hash with no ref, with any source kind, and needs a profile credential
- **THEN** no profile opens and the plan fails with job.ErrSecretsWithheld
- **AND** the error names the setting reviewRequestPlans.profiles and its value none

#### Scenario: Start by a file set
- **WHEN** a plan starts by a file set with no ref, with any source kind, and needs a profile credential
- **THEN** no profile opens and the plan fails with job.ErrSecretsWithheld
- **AND** the error names the setting reviewRequestPlans.profiles and its value none

#### Scenario: Protected ref with another source kind
- **WHEN** a plan with the source kind api runs for a protected ref and needs a profile credential
- **THEN** the profile rule of the ref does not refuse the open

### Requirement: Replacement

When a newer push reaches the same review request, the server SHALL replace the older plan of the same trigger.

#### Scenario: Newer push
- **WHEN** a newer push arrives before the older plan ends
- **THEN** the older plan is canceled and the newer plan proceeds
- **AND** the record of the older plan says "replaced by the plan for" and the commit of the newer push

### Requirement: Default paths

While a review-request-push trigger has no paths of its own, the server SHALL use the working directory of the code location of the unit as its paths, and SHALL show that directory and its origin in each answer.

#### Scenario: No paths
- **WHEN** a person saves a review-request-push trigger with no paths or with an empty list
- **THEN** the answer shows the working directory of the unit in `paths` and `unit` in `pathsOrigin`

#### Scenario: The directory changes
- **WHEN** the working directory in the unit settings changes after the save
- **THEN** the next read of the trigger shows the new directory

#### Scenario: No directory
- **WHEN** the unit settings set no working directory
- **THEN** the answer shows `.`, the root of the repository, in `paths` and `built-in-default` in `pathsOrigin`

#### Scenario: Own paths
- **WHEN** a person saves the trigger with the paths `modules/**` and `net`
- **THEN** each answer shows these two paths in this order and `trigger` in `pathsOrigin`

#### Scenario: The directory is not a pattern
- **WHEN** the working directory in the unit settings is `envs/*`
- **THEN** the trigger watches only the directory with that name, and not each directory below `envs`

### Requirement: Paths validation

If a save has a paths pattern that is empty, absolute, not in its shortest form or outside the repository, or has more than 64 patterns, or has paths on a trigger of another kind, then the server SHALL refuse the save with 400 and the code `trigger.invalid`, and SHALL store no change. The message names a refused pattern.

#### Scenario: Bad pattern
- **WHEN** a person saves the paths ../x or /x
- **THEN** the server refuses the save with a request error that names the pattern

#### Scenario: Another kind
- **WHEN** a person saves a schedule trigger with paths
- **THEN** the server refuses the save and stores no change

#### Scenario: Stored row that is not valid
- **WHEN** a backup holds a trigger with the paths ../x
- **THEN** the restore fails and the server serves no such trigger

### Requirement: Run-as principal of a push plan

When a push starts a plan, the server SHALL start it as the run-as principal of the trigger. If the trigger has no run-as principal, then the server SHALL start no plan and SHALL write a denied audit entry with the reason `trigger.run-as-denied`.

#### Scenario: No run-as principal
- **WHEN** a push matches a trigger with no run-as principal
- **THEN** no plan starts and the audit log has one denied entry that names the trigger

### Requirement: Credentials need known people

If the opener of the review request or a pusher of its head is not linked to a principal that holds `unit:run-plan`, then the server SHALL run the plan with no provider credentials, no state, no secret outputs and no outbound network, and SHALL refuse each approval of that plan.

#### Scenario: Pusher with no link
- **WHEN** a pusher of the head has no linked principal
- **THEN** the plan runs without credentials and no person can approve it

### Requirement: Refuse a push trigger without a runner pool

When a person saves a `review-request-push` trigger that is on, or enables one, in a namespace that has no runner pool with the purpose `jobs`, the server SHALL refuse the request with 409 and the error code `runner.pool-required` and SHALL store no trigger change. A save that leaves the trigger off SHALL need no runner pool.

#### Scenario: No runner pool refused
- **WHEN** a person saves a `review-request-push` trigger that is on in a namespace with no runner pool for jobs
- **THEN** the server answers 409 with the code `runner.pool-required` and the errorArgs `purpose` with the value `jobs` and `feature` with the value `run-triggers`, and stores no trigger change.

### Requirement: Push without a runner pool

When a push reaches a review request and the namespace of a matching unit has no runner pool with the purpose `jobs`, the server SHALL start no plan for that unit and SHALL write an audit entry with the code `runner.pool-required`.

#### Scenario: No runner pool when due
- **WHEN** the last runner pool for jobs of the namespace was deleted and a push reaches a review request
- **THEN** the server starts no job, writes an audit entry with the code `runner.pool-required`, and names the trigger and the head commit in the audit entry.
