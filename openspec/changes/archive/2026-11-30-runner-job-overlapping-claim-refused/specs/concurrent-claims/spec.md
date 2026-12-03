## ADDED Requirements

### Requirement: Refuse overlapping runner claim

When a runner job registers a claim that names a resource instance of an accepted claim of the same workspace, the server SHALL store the new claim in state refused with the blocking claim ID before any apply starts.

#### Scenario: Overlap with running claim
- **WHEN** job C registers a claim that names a resource instance of accepted claim A of the same workspace
- **THEN** the server stores claim C as refused with the ID of claim A and starts no apply for job C

#### Scenario: Disjoint instances accepted
- **WHEN** job C registers a claim on resource instances that claim A does not name
- **THEN** the server does not refuse claim C for overlap

#### Scenario: Idempotent retry of refusal
- **WHEN** job C retries the registration with the same job ID and claim ID after a 503 that came before the commit
- **THEN** the server answers the 409 with the same blocking claim ID and stores no duplicate claim

#### Scenario: Retry after the block
- **WHEN** job C retries the registration with its job token after the refusal is committed
- **THEN** the server answers 401 because the token of a blocked job is not live, and the job read shows the state blocked, the blocking claim ID and the overlapping resource address

### Requirement: Name blocking claim

When the server refuses a claim, the server SHALL include the blocking claim ID in the refusal.

#### Scenario: Refusal answer
- **WHEN** the server refuses claim C because of claim A
- **THEN** the 409 answer carries the claim ID of claim A and the overlapping resource address

#### Scenario: Two blockers
- **WHEN** claim C overlaps two accepted claims of the same workspace
- **THEN** the 409 answer carries the earliest accepted blocking claim ID of the same workspace

### Requirement: Blocked job ends without provider calls

When the claim of a runner job is refused, the server SHALL move that job to status blocked.

#### Scenario: Overlapping runner job
- **WHEN** claim C of a runner job is refused while claim A applies
- **THEN** job C ends as blocked and the provider log holds no call from job C

### Requirement: Runner serves next job after refusal

When the claim of a runner job is refused, the runner SHALL end only that job and keep polling for the next job.

#### Scenario: Next job after a refusal
- **WHEN** job C is refused and ends as blocked, and the server then offers job D on another unit
- **THEN** the same runner claims and runs job D, and the runner loop does not stop

### Requirement: Blocked status is final

When a blocking claim ends, the server SHALL keep the blocked job in status blocked.

#### Scenario: Blocker ends
- **WHEN** claim A ends after job C was blocked by claim A
- **THEN** job C stays blocked and a new job with a new claim is needed

### Requirement: Serialize parallel registrations

While two overlapping registrations run in parallel, the server SHALL accept at most 1 claim of the overlapping set for the workspace.

#### Scenario: Two claims at once
- **WHEN** two runner jobs register overlapping claims of the same workspace in parallel
- **THEN** 1 claim of the overlapping set is accepted for the workspace and the other is refused with the first claim as blocker

### Requirement: Authorize refusal read

When a caller reads a refused claim, the server SHALL check the job read action on the job object.

#### Scenario: Denied refusal reader
- **WHEN** a caller without the job read action reads a refused claim
- **THEN** the server denies the read and reveals neither the blocker ID nor the resource address

### Requirement: Release block at claim end

When an accepted claim ends by completion, failure, or lease loss, the server SHALL release its block.

#### Scenario: Blocking claim completes
- **WHEN** claim A completes
- **THEN** a later claim over the same resource is accepted

#### Scenario: Runner crash
- **WHEN** the runner of claim A crashes and its lease ends
- **THEN** a later claim over the same resource is accepted after the lease loss

### Requirement: Enforce accepted claim at apply

When a runner starts an apply without an accepted claim for its job, the server SHALL deny the apply.

#### Scenario: Apply with refused claim
- **WHEN** a runner with a refused claim starts the apply phase
- **THEN** the server denies the apply with 409 that names the blocking claim

#### Scenario: Stale runner after lease loss
- **WHEN** the runner of an ended claim starts or continues the apply phase
- **THEN** the server denies the apply with 409 and accepts no state from it

### Requirement: Record refusal in audit log

When the server refuses a claim, the server SHALL write an audit entry that names the refused claim and the blocking claim.

#### Scenario: Refusal audit
- **WHEN** the server refuses claim C because of claim A
- **THEN** the audit log holds one entry with both claim IDs and the overlap reason

### Requirement: Refuse hostile claim address

When a runner job registers a claim with an address that is not a valid resource address, the server SHALL answer 422 and store no claim.

#### Scenario: Address too long
- **WHEN** a runner job registers a claim with an address longer than 256 characters
- **THEN** the server answers 422 and stores no claim

#### Scenario: Address with a hidden character
- **WHEN** a runner job registers a claim with an address that holds a control, format or bidirectional character
- **THEN** the server answers 422 and stores no claim

#### Scenario: Refusal never loops
- **WHEN** the server refuses a claim for any stored address
- **THEN** the job ends as blocked, its job token is not live, and the answer is the documented 409 and never a 500

### Requirement: Record denial of apply and of refusal read

When the server denies an apply without an accepted claim, or denies the read of a refused claim, the server SHALL write an audit entry with the outcome denied.

#### Scenario: Apply denied
- **WHEN** a runner with no accepted claim starts or records an apply phase
- **THEN** the server denies it with 409 and the audit log holds one entry with the job ID, the phase and the claim state

#### Scenario: Refusal read denied
- **WHEN** a caller without the job read action reads a refused claim
- **THEN** the audit log holds one entry with outcome denied, the caller, the workspace and the action job:read
