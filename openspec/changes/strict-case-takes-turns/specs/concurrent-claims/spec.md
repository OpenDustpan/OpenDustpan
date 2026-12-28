## ADDED Requirements

### Requirement: Data source claim is strict

When a runner job registers a claim, the server SHALL read the newest stored plan of the job. The server SHALL mark the claim strict with the case `data-source` when the plan reads a data source, and with the case `data-source-unproven` when the plan does not prove that it reads none.

#### Scenario: Nested read
- **WHEN** a saved plan reads a data source in a nested module
- **THEN** the claim is strict with the case `data-source`

#### Scenario: Managed resources only
- **WHEN** a complete saved plan holds managed resources alone
- **THEN** the claim is not strict

#### Scenario: Bad plan
- **WHEN** the saved plan is missing, malformed, too large or belongs to a job of another workspace
- **THEN** the claim is strict with the case `data-source-unproven`

#### Scenario: Job with no apply phase
- **WHEN** a job that only plans registers a claim, and its saved plan reads a data source or proves nothing
- **THEN** the server answers 403, stores no claim and ends no claim

### Requirement: Claim holds for one plan

When a runner job registers a claim, the server SHALL store the ID of the newest stored plan of the job, also when it cannot read that plan. When the job holds an accepted claim for an older plan, the server SHALL end that claim in the same transaction. When the plan of the registration is not the newest stored plan of the job in that transaction, the server SHALL end no claim, store no claim and answer 503. The server SHALL refuse the apply of a job whose newest stored plan is not the plan of its claim.

#### Scenario: Plan again in the same job
- **WHEN** a job registers a claim, plans again, and starts its apply under the first claim
- **THEN** the server refuses the apply before any provider call and records the denial

#### Scenario: New claim for the new plan
- **WHEN** the job registers the same base and addresses again after it planned again
- **THEN** the server ends the claim of the first plan, records why, and accepts a new claim

#### Scenario: Late registration for the older plan
- **WHEN** a registration that read the first plan reaches the store after the job registered a claim for its second plan
- **THEN** the server answers 503, and the claim of the second plan stays accepted

#### Scenario: Registration while the job plans again
- **WHEN** a job that holds an accepted claim registers before its new plan is stored
- **THEN** the server answers 503, the old claim stays accepted, and the job is not blocked

#### Scenario: Retry while a store fails
- **WHEN** a job sends its registration again and the server cannot read the same plan any more
- **THEN** the server answers with the stored claim

#### Scenario: Job store down
- **WHEN** a job registers a claim and the job store does not answer
- **THEN** the server answers 503 and stores no claim

### Requirement: Strict claim takes turns

While a strict claim is accepted, the server SHALL refuse each other claim of the workspace. While another claim is accepted, the server SHALL refuse a strict claim. The refusal SHALL name the blocking claim, and the case when the two claims share no address.

#### Scenario: Strict claim during an apply
- **WHEN** job D registers a strict claim while the claim of job A is accepted
- **THEN** the server answers 409 with the claim of A and the case, and job D ends as blocked

#### Scenario: Claim during a strict apply
- **WHEN** a job registers a disjoint claim while a strict claim is accepted
- **THEN** the server answers 409 with the strict claim and its case

#### Scenario: Two strict claims at once
- **WHEN** two jobs register strict claims with disjoint addresses in parallel
- **THEN** the server accepts one claim and refuses the other

#### Scenario: Shared address and a strict case
- **WHEN** a runner job shares an address with the selected blocker
- **THEN** the refusal still names the address and the single refusal audit records `strictConflict` only if either claim is strict, preferring the registering case on a tie
- **AND** replaying the registration adds no second refusal entry

#### Scenario: Invalid stored conflict
- **WHEN** an accepted holder lacks an ID, principal or base, has an end time or invalid state fields, or the matching refusal fails validation, or either belongs to another workspace
- **THEN** registration returns 422 with the generic invalid claim error, reveals no stored value and writes no claim, job block or refusal audit entry

#### Scenario: Release without a second submission
- **WHEN** the last conflicting claim ends, D is first in line and still eligible, and the developer submits nothing else
- **THEN** the job service starts exactly one new job E, D stays blocked, and E plans from current state and registers its own claim before any apply

### Requirement: Automatic continuation of a strict wait

The server SHALL persist one wait per runner job refused because either claim is strict. It SHALL preserve FIFO order within the workspace across restart and failover. The job service SHALL start a linked successor automatically when the wait reaches the head, the conflict has cleared and fresh admission succeeds. It SHALL keep the predecessor terminal and SHALL NOT start an apply automatically or carry over consent.

#### Scenario: Wait and release race
- **WHEN** the holder ends between the refusal commit and the transition to blocked and the service restarts
- **THEN** the service recovers the wait, confirms the terminal block and starts exactly one successor even without another release event

#### Scenario: Another holder or earlier waiter
- **WHEN** the named blocker ends but another conflict remains or another wait is ahead
- **THEN** the wait stays visible and the service starts no job for it

#### Scenario: Concurrent recovery
- **WHEN** two instances recover the same eligible wait and the winner loses its commit response
- **THEN** recovery finds one durable successor link, one new job and one start record and never dispatches a second job for that wait

#### Scenario: Ordinary overlap
- **WHEN** neither claim is strict and they share an address
- **THEN** the refused job stays blocked without an automatic successor

#### Scenario: Strict holder and shared address
- **WHEN** a runner overlaps an address of a strict holder
- **THEN** the service keeps the address refusal and records the strict cause for the wait even when the response names only the address

### Requirement: Fresh admission and consent

The service SHALL check current identity, authority, policy, cancellation, approval state and base before it commits or dispatches work. Each successor SHALL use a new plan and claim. Only fresh approval bound to that plan and current base SHALL permit apply.

#### Scenario: Revocation or unreadable dependency
- **WHEN** the owner loses access, the request is cancelled, policy denies it or a required read fails before admission
- **THEN** the service creates no successor, dispatches nothing and records no success

#### Scenario: State changes after planning
- **WHEN** the base changes after E plans or only D has approval
- **THEN** no apply starts and the service requires a current plan, its own claim and new consent

#### Scenario: Authorized job reads
- **WHEN** a caller can read both jobs
- **THEN** D shows the case, blocker, wait outcome and link to E, and E links back to D

#### Scenario: Restricted job reads
- **WHEN** a caller lacks access to the linked job in either direction
- **THEN** the read reveals no protected identifier, name, reason, metadata or indication of the linked object's existence

### Requirement: Strict claim uses the current base

When the base of a strict claim is not the current state version, the server SHALL answer 422 and store no claim.

#### Scenario: Older base
- **WHEN** a strict claim names an older state version, and no later version touched its addresses
- **THEN** the server answers 422 and stores no claim

### Requirement: Strict upload commits the whole document

When a job uploads state under a live strict claim, the server SHALL store the data resources, the outputs and the claimed managed instances of the upload, with the serial of the current state version plus 1. A managed instance that the claim does not name keeps its stored form, except the members that OpenTofu copies from the configuration, which come from the upload. The server SHALL refuse an upload that changes a managed resource instance outside the claim.

#### Scenario: Data resource in the upload
- **WHEN** the upload changes a data resource and a managed instance of the claim
- **THEN** the server commits both

#### Scenario: Instance outside the claim
- **WHEN** the upload changes a managed instance that the claim does not name
- **THEN** the server answers 422 and stores no state version

### Requirement: History names case

When a strict claim makes a state version, the server SHALL record the strict case in the history.

#### Scenario: Case in history
- **WHEN** a job publishes a state version under a strict claim
- **THEN** the history item names the case

### Requirement: Direct write refused

While a strict claim is accepted, the server SHALL answer 423 to a state write of a caller that is not the job of that claim. The server SHALL accept a direct write of the job of the claim only when the current state version is the base of the claim or a version of that job.

#### Scenario: Direct write of the job of the claim
- **WHEN** the job of the strict claim writes its state through the HTTP backend
- **THEN** the server stores the state, and answers 409 when another version became current after the base

#### Scenario: Direct write
- **WHEN** a restore or a write through the HTTP backend arrives while a strict claim is accepted
- **THEN** the answer is 423 with the holder and the case

#### Scenario: Upload with only the upload URL
- **WHEN** an upload of another caller arrives while a strict claim is accepted
- **THEN** the answer is 423 with a fixed text that holds no claim, no job and no case, and the log of the server names them

## MODIFIED Requirements

### Requirement: Register disjoint claim

When a caller with unit:claim-register on the workspace registers a non-replace claim disjoint from each accepted claim, and neither claim is strict, the server SHALL store the claim with state accepted, start time and principal.

#### Scenario: Second disjoint claim accepted
- **WHEN** a runner job registers a non-replace claim that is not strict and shares no address with each accepted claim, and no accepted claim is strict
- **THEN** the server stores the second claim as accepted with start time and principal and keeps the first accepted

#### Scenario: Local wrapper claim accepted
- **WHEN** a local wrapper with the action registers a disjoint non-replace claim through the same route
- **THEN** the server stores the claim as accepted with a principal and no runner job ID

### Requirement: Reject touched stale base

When a later state version touched an address of the claim after its base, the server SHALL answer 422 and store no claim. A touch is after the base when it names another version that was not finalized before the base. The server SHALL order versions by finalize time, never by serial. A touch at or before the base SHALL NOT refuse the claim. After a restore, the server SHALL count the current version of each workspace as a touch of every address, at its latest finalize time.

#### Scenario: Touched base rejected
- **WHEN** a later version touched an address of the claim after its base
- **THEN** the server answers 422 with the touching version and stores no claim

#### Scenario: Untouched older base accepted
- **WHEN** no later version touched an address of a disjoint claim on an older base, and the claim is not strict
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
- **THEN** the server answers 401 because the token of a blocked job is not live, and the job read shows the state blocked, the blocking claim ID and the overlapping resource address or the strict case

### Requirement: Name blocking claim

When the server refuses a claim, the server SHALL include the blocking claim ID in the refusal.

#### Scenario: Refusal answer
- **WHEN** the server refuses claim C because of claim A
- **THEN** the 409 answer carries the claim ID of claim A and the overlapping resource address, or the strict case when the two claims share no address

#### Scenario: Two blockers
- **WHEN** claim C overlaps two accepted claims of the same workspace
- **THEN** the 409 answer carries the earliest accepted blocking claim ID of the same workspace
