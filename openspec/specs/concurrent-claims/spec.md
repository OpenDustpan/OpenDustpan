# concurrent-claims Specification

## Purpose
A claim is a record that a runner job holds a set of resource addresses of one workspace for a planned apply. This capability covers how the server registers, lists, refuses, audits and ends claims, so that two runner jobs that change different resources of the same workspace can run at the same time. It covers authorization of the call, the checks on the base state version, idempotent retry, and the end of a claim by release or expiry. It does not cover the merge of the state after the applies.

## Requirements

### Requirement: Register disjoint claim

When a caller with unit:claim-register on the workspace registers a non-replace claim disjoint from each accepted claim, the server SHALL store the claim with state accepted, start time and principal.

#### Scenario: Second disjoint claim accepted
- **WHEN** a runner job registers a non-replace claim that shares no address with each accepted claim
- **THEN** the server stores the second claim as accepted with start time and principal and keeps the first accepted

#### Scenario: Local wrapper claim accepted
- **WHEN** a local wrapper with the action registers a disjoint non-replace claim through the same route
- **THEN** the server stores the claim as accepted with a principal and no runner job ID

### Requirement: Refuse overlapping claim

When a caller registers a non-replace claim that shares an address with an accepted claim, the server SHALL answer 409 with the blocking claim ID and store no claim.

#### Scenario: Overlap refused
- **WHEN** a caller registers a claim that shares an address with an accepted claim
- **THEN** the server answers 409 with the blocking claim ID and stores no claim

### Requirement: Reject empty claim set

When a caller registers a claim with an empty resource set, the server SHALL answer 422 and store no claim.

#### Scenario: Empty set rejected
- **WHEN** a caller registers an empty set
- **THEN** the server answers 422 and stores no claim

### Requirement: Reject touched stale base

When a later state version touched an address of the claim after its base, the server SHALL answer 422 and store no claim. A touch is after the base when it names another version that was not finalized before the base. The server SHALL order versions by finalize time, never by serial. A touch at or before the base SHALL NOT refuse the claim. After a restore, the server SHALL count the current version of each workspace as a touch of every address, at its latest finalize time.

#### Scenario: Touched base rejected
- **WHEN** a later version touched an address of the claim after its base
- **THEN** the server answers 422 with the touching version and stores no claim

#### Scenario: Untouched older base accepted
- **WHEN** no later version touched an address of a disjoint claim on an older base
- **THEN** the server stores the claim as accepted

#### Scenario: Touch in the base accepted
- **WHEN** the only touch of an address of the claim is of the base or of a version finalized before the base
- **THEN** the server stores the claim as accepted

#### Scenario: Later version with a lower serial
- **WHEN** a version finalized after the base, with a lower serial than the base, touched an address of the claim
- **THEN** the server answers 422 with that version and stores no claim

#### Scenario: Base with no finalize time
- **WHEN** the base has no finalize time and another version touched an address of the claim
- **THEN** the server answers 422 with that version and stores no claim

#### Scenario: Base before a restore
- **WHEN** a claim names a base other than the current state version after a restore
- **THEN** the server answers 422 with the current state version and stores no claim

#### Scenario: Current version after a restore
- **WHEN** a claim names the current state version after a restore
- **THEN** the server stores the claim as accepted

#### Scenario: Version committed after a restore
- **WHEN** a claim names a version that committed after a restore
- **THEN** the server stores the claim as accepted

#### Scenario: Damaged touch fails closed
- **WHEN** the store holds a touch row with no address, null addresses, or a touch of every address that names an address
- **THEN** the registration fails and the server stores no claim

### Requirement: Replace claim is a conflict until the closure test

When a caller registers a claim that holds a replace action, the server SHALL answer 409 with the code `claim.closure-unproven` and store no claim, because this change does not prove the closure of a replacement.

#### Scenario: Replace refused
- **WHEN** a claim holds a replace action
- **THEN** the server answers 422 and stores no claim

### Requirement: Authorize claim registration

When a caller without unit:claim-register on the workspace registers a claim, the server SHALL answer 403 and store no claim.

#### Scenario: Missing action denied
- **WHEN** a caller without the action registers a claim
- **THEN** the server answers 403 and stores no claim

### Requirement: Read claim list

When a caller with unit:read on the workspace lists claims, the server SHALL return each claim with its state, base, address set, principal, start time and end time.

#### Scenario: List shows both claims
- **WHEN** a caller lists claims after two disjoint registrations
- **THEN** the server lists both claims with state, base, address set, principal, start time and end time when set

### Requirement: Idempotent claim retry

When the same job sends the same base state version and the same normalized address set again, the server SHALL return the same claim ID without a second record.

#### Scenario: Same content retried
- **WHEN** the same job sends the same base and the same set again
- **THEN** the server answers success with the same claim ID and stores no second record

#### Scenario: Different set is a new claim
- **WHEN** the same job sends the same base with a different address set
- **THEN** the server checks the new set and stores a new claim ID when disjoint

### Requirement: Claim audit record

When the server accepts a claim, the server SHALL write one audit entry with the claim ID and the job ID when present.

#### Scenario: Acceptance recorded
- **WHEN** the server accepts a claim
- **THEN** the audit log holds one entry with the claim ID, the job ID when present and the base state version

### Requirement: Reject bad workspace or base

When a caller registers a claim on a missing, deleted or locked workspace or with an unknown base state version, the server SHALL answer 404, 410 or 422 and store no claim.

#### Scenario: Unknown workspace or base rejected
- **WHEN** a caller registers a claim on a missing, deleted or locked workspace or with an unknown base
- **THEN** the server answers 404, 410 or 422 and stores no claim

### Requirement: Release and expiry of claim

When the job of an accepted claim ends or its lease expires, the server SHALL mark the claim ended with an end time.

#### Scenario: Job end releases
- **WHEN** the job of an accepted claim ends or fails
- **THEN** the server marks the claim ended with an end time

#### Scenario: Crash expires
- **WHEN** its runner crashes or its lease expires
- **THEN** the server marks the claim ended with an end time

#### Scenario: Job token claims end with their jobs
- **WHEN** two runner jobs on one workspace each register a disjoint claim with the job token of their phase, and then each job ends
- **THEN** the server accepts both claims, and marks each claim ended with an end time when its own job ends, while the claim of the other job stays accepted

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

### Requirement: End the claim of a job with the durable claim of its phase

When the current phase of a runner job holds no live durable claim and the job did not end, the server SHALL end each accepted apply claim of the job within one run of the claim expiry, and SHALL write one audit entry by the server for each end with the reason `claim ended: the durable claim of the job ended` and the job ID.

#### Scenario: Runner stops during the apply
- **WHEN** the runner of a job with an accepted claim stops and the durable claim of the phase of the job expires
- **THEN** the next claim expiry run ends the claim, writes the audit entry, and a later claim over the same address is accepted

#### Scenario: Live run keeps its claim
- **WHEN** the operation of the current phase of the job runs and its durable claim did not expire
- **THEN** the claim expiry run keeps the claim accepted

#### Scenario: Job that the server cannot read
- **WHEN** the claim expiry run cannot read the job or the operation of its phase
- **THEN** the claim stays accepted and the next run reads the job again

#### Scenario: Job ended or unknown
- **WHEN** the job of an accepted claim is terminal or the job store does not know it
- **THEN** the claim expiry run ends the claim with the reason `claim ended: the job ended`

#### Scenario: Run that a runner renews or takes over during the run of the claim expiry
- **WHEN** the claim expiry run read the job and its operation, and before it ends the claims the durable claim of the phase is renewed or taken over, or the clock of the server runs ahead of the clock of the store
- **THEN** the store checks the job and the operation of its phase again, at the clock of the store, in the transaction of the end, and ends no claim while the phase holds a live durable claim

#### Scenario: Unknown cause
- **WHEN** a caller of the registry, of a claim store or of the audit entry builder gives a cause of an end that the code did not write
- **THEN** the call fails with `ErrClaimInvalid` and no claim ends
