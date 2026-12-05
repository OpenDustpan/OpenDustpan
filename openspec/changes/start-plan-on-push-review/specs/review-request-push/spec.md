## ADDED Requirements

### Requirement: Push starts plans

When a push reaches a review request, the server SHALL start a plan job for each matching unit at the head commit of the push.

#### Scenario: Push starts plan
- **WHEN** a push reaches a review request that targets the repository and branch of the code location of a unit
- **THEN** a plan job starts at the head commit with source kind forge

### Requirement: Paths filter

When a push touches no path of the filter of a trigger, the server SHALL start no plan for that trigger.

#### Scenario: Unrelated push
- **WHEN** a push touches no file under the paths of the trigger
- **THEN** no plan starts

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

### Requirement: Default paths

When a trigger is saved with empty paths, the server SHALL store the cleaned working directory of the code location as the filter.

#### Scenario: Empty paths
- **WHEN** a trigger is saved with empty paths
- **THEN** the stored filter is the cleaned working directory

### Requirement: Paths validation

If NewTrigger gets an empty, absolute or escaping paths pattern, then the server SHALL refuse the save with an error that names the pattern.

#### Scenario: Bad pattern
- **WHEN** NewTrigger gets the pattern ../x or /x
- **THEN** the save is refused with a request error that names the pattern

### Requirement: Refuse a push trigger without a runner pool

When a person saves or enables a `review-request-push` trigger in a namespace that has no runner pool with the purpose `jobs`, the server SHALL refuse the request with 409 and the error code `runner.pool-required` and SHALL store no trigger change.

#### Scenario: No runner pool refused
- **WHEN** a person saves a `review-request-push` trigger in a namespace with no runner pool for jobs
- **THEN** the server answers 409 with the code `runner.pool-required` and the errorArgs `purpose` with the value `jobs` and `feature` with the value `review-request-plans`, and stores no trigger change.

### Requirement: Push without a runner pool

When a push reaches a review request and the namespace of a matching unit has no runner pool with the purpose `jobs`, the server SHALL start no plan for that unit and SHALL write an audit entry with the code `runner.pool-required`.

#### Scenario: No runner pool when due
- **WHEN** the last runner pool for jobs of the namespace was deleted and a push reaches a review request
- **THEN** the server starts no job, writes an audit entry with the code `runner.pool-required`, and names the trigger and the head commit in the audit entry.
