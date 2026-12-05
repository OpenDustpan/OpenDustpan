## ADDED Requirements

### Requirement: Serve claim base

When a job with an accepted claim reads state, the server SHALL return the state version named by the claim.

#### Scenario: Read under claim returns base
- **WHEN** a job with an accepted claim reads workspace state
- **THEN** the server returns the state version named by the claim, not the latest state version

### Requirement: Read without claim

When a principal reads workspace state without a claim, the server SHALL return the latest state version.

#### Scenario: Read without claim returns latest
- **WHEN** a principal reads without a claim
- **THEN** the server returns the latest state version

#### Scenario: Pruned base fails closed
- **WHEN** a claim names a base that is pruned or deleted
- **THEN** the server refuses with base-superseded and creates no state

### Requirement: Merge disjoint uploads

When a job uploads state under an accepted claim, the server SHALL merge the upload one resource instance at a time onto the current state version.

#### Scenario: Two disjoint uploads merge without loss
- **WHEN** two accepted claims upload disjoint resource instance changes
- **THEN** the final state holds the changed instances of both uploads and no other instance changes

#### Scenario: Double-changed instance is refused
- **WHEN** an upload changes an instance already changed after its base
- **THEN** the server refuses the later upload with instance-conflict and keeps current state unchanged

#### Scenario: Delete counts as change
- **WHEN** one job deletes an instance that another job changed after the shared base
- **THEN** the server refuses the later upload with instance-conflict

### Requirement: Non-instance fields

Where an upload changes root outputs, lineage, terraform version, or check results beyond resource instances, the server SHALL refuse a per-instance merge.

#### Scenario: Root outputs change takes whole-unit path
- **WHEN** an upload changes root outputs
- **THEN** the server holds the whole-unit lock and refuses a per-instance merge

#### Scenario: Replacement is conflicting
- **WHEN** two uploads replace the same instance from one base
- **THEN** the server treats the delete and the create as changes to the same instance and refuses the later upload

#### Scenario: Lineage or version drift takes whole-unit path
- **WHEN** an upload carries a lineage or terraform version different from current state
- **THEN** the server holds the whole-unit lock and refuses a per-instance merge

### Requirement: Atomic serial commit

When the server merges an upload under a claim, the server SHALL commit the merged state version with the next serial in one fenced transaction with compare-and-swap on the current serial.

#### Scenario: Failed merge writes nothing
- **WHEN** a merge under a claim fails its checks
- **THEN** no new state version appears and the current serial stays unchanged

#### Scenario: Concurrent commits elect one winner
- **WHEN** two merges commit from the same current serial
- **THEN** one commit wins with the next serial and the other fails with instance-conflict for retry from latest

#### Scenario: Crash mid-merge leaves no half state
- **WHEN** the server crashes mid-merge
- **THEN** restart shows the prior current version with no new version and no partial version

### Requirement: Fence and claim check

While a claim is active, the server SHALL reject a state write that carries a mismatched fence for the workspace.

#### Scenario: Mismatched fence is rejected
- **WHEN** a state write carries a mismatched fence for the workspace
- **THEN** the server rejects the write and keeps the current state version unchanged

#### Scenario: Expired claim is rejected
- **WHEN** a claim expires between read and commit
- **THEN** the server rejects the commit with 409 and the code claim.ended and keeps current state unchanged

#### Scenario: Foreign claim is rejected
- **WHEN** an upload carries a claim of another workspace
- **THEN** the server rejects the write with no state change

### Requirement: Superseded base

If an upload under a claim names a base older than the current state version, then the server SHALL refuse the upload when its instance set intersects a later change.

#### Scenario: Superseded base is refused
- **WHEN** an upload names a base serial below the current serial with a changed instance in its set
- **THEN** the server refuses the upload with base-superseded and creates no state version

### Requirement: Empty upload

If an upload under a claim holds no resource instance change, then the server SHALL reject the upload without creating a state version.

#### Scenario: Empty upload creates nothing
- **WHEN** an upload under a claim holds no resource instance change
- **THEN** the server rejects the upload without creating a state version

### Requirement: Hostile upload

If an upload under a claim holds malformed state, a lineage mismatch, or an instance outside the claim, then the server SHALL reject the upload without creating a state version.

#### Scenario: Malformed state is rejected
- **WHEN** an upload holds invalid state JSON
- **THEN** the server rejects the upload with bad-state and creates no state version

#### Scenario: Lineage mismatch is rejected
- **WHEN** an upload under a claim carries a lineage different from the workspace lineage
- **THEN** the server rejects the upload and keeps current state unchanged

#### Scenario: Outside-claim instance is rejected
- **WHEN** an upload touches an instance outside its claim
- **THEN** the server rejects the upload with no state change

### Requirement: Strict whole-unit cases

Where a strict whole-unit case applies to a run, the server SHALL hold the whole-unit lock for the run.

#### Scenario: Data source run holds lock
- **WHEN** a run with a data source block in its plan starts while an apply runs
- **THEN** the server answers 423 whole-unit-locked and the run starts its apply only after the running apply ends

#### Scenario: Provider from resources holds lock
- **WHEN** a run uses a provider with settings from resources
- **THEN** the server answers 423 whole-unit-locked until the running apply ends

#### Scenario: Root outputs change holds lock
- **WHEN** a plan changes root outputs
- **THEN** the server answers 423 whole-unit-locked until the running apply ends

#### Scenario: Client-encrypted state holds lock
- **WHEN** a run uses client-encrypted state
- **THEN** the server answers 423 whole-unit-locked until the running apply ends

#### Scenario: Version mismatch holds lock
- **WHEN** a run reports a version or lineage mismatch with current state
- **THEN** the server answers 423 whole-unit-locked until the running apply ends

#### Scenario: Local run without wrapper holds lock
- **WHEN** a local run without a job credential writes while a runner apply runs
- **THEN** the server answers 423 whole-unit-locked and a concurrent runner job waits

### Requirement: Capability retry and force

When a client retries a finalized upload with the same capability and the same content, the server SHALL return the published version without creating a second version.

#### Scenario: Same capability retry succeeds
- **WHEN** a client retries a finalized upload with the same capability and the same content
- **THEN** the retry returns the published version with no second version

#### Scenario: Force upload keeps fence
- **WHEN** a forced write arrives under a claim
- **THEN** the server skips lineage and serial checks and still checks the fence and the lock

#### Scenario: Refused merge leaves orphan-free state
- **WHEN** a merge is refused after its blob write
- **THEN** no version appears and no blob remains reachable from state after the attempt deadline

### Requirement: Lock release

When a whole-unit lock holder dies without release, the server SHALL release the lock after its lease expires.

#### Scenario: Dead holder lock expires
- **WHEN** a whole-unit lock holder dies without release
- **THEN** the server releases the lock after its lease and lets the next waiter proceed

### Requirement: Create-time claim binding

When a job token creates a state version, the server SHALL store the job of that token with the pending version at create. At upload, the server SHALL find the claim of that job on the workspace of the version. When the job holds an accepted apply claim there, the upload SHALL take the claim-bound merge path with the base of that claim. The upload of that version SHALL take the claim-bound merge path. A header, a query value or a body of the upload request SHALL NOT select the path.

#### Scenario: Create binds the accepted claim
- **WHEN** a job token creates a state version and its job holds an accepted claim on the workspace
- **THEN** the pending version stores the job, and its upload merges against the base state version of that claim

#### Scenario: Upload by capability merges
- **WHEN** a client sends the upload of a claim-bound version with the capability in the path and no Authorization header
- **THEN** the server merges the upload under the stored claim and commits the next serial

#### Scenario: Claim-bound merge beats plain upload
- **WHEN** a client uploads a claim-bound version with the capability minted at create
- **THEN** the server takes the merge path and writes no unmerged state

#### Scenario: Request cannot select the path
- **WHEN** an upload of a version that is not claim-bound carries a header, a query value or a body that names a claim
- **THEN** the server ignores the claim name and takes the existing path

#### Scenario: No accepted claim keeps the existing path
- **WHEN** a job token whose job has no accepted or ended claim on the workspace creates and uploads a state version
- **THEN** the upload takes the existing whole-unit-lock path

#### Scenario: No job keeps the existing path
- **WHEN** a principal that is not a job token creates and uploads a state version
- **THEN** the server takes the existing path with no case added to or removed from the six whole-unit cases

#### Scenario: Foreign claim is not bound
- **WHEN** a create carries the job token of a job whose claim is on another workspace
- **THEN** the upload finds no claim of that job on the workspace and takes the existing path

#### Scenario: Capability of another version is refused
- **WHEN** an upload for version A carries the capability of version B
- **THEN** the server answers 403 and changes no state

### Requirement: Claim liveness at upload

While a claim-bound upload commits, the server SHALL check in the commit transaction, with the namespace fence, that the claim is live.

#### Scenario: Ended claim refuses the upload
- **WHEN** the claim of a claim-bound version ends between create and commit
- **THEN** the server answers 409 with the code claim.ended and writes nothing

#### Scenario: Capability after the claim ended
- **WHEN** a client uses the capability of a claim-bound version after its claim ended
- **THEN** the server answers 409 with the code claim.ended and cannot write unmerged state with that capability

#### Scenario: Claim ended before the upload
- **WHEN** the job of a version has only an ended claim on the workspace when the upload arrives
- **THEN** the server answers 409 with the code claim.ended, not a claim-required refusal, and writes nothing

#### Scenario: Merge records the touched addresses
- **WHEN** a claim-bound upload commits
- **THEN** the server records the version and the addresses of the changed instances as a touch of the workspace, so a later claim with an older base fails the touched-base check

### Requirement: Claim-bound upload retry

When a client retries a finalized claim-bound upload with the same capability and the same content, the server SHALL answer 200 with no second merge and no second serial, and SHALL return the merged result stored at finalize.

#### Scenario: Retry with same content answers 200
- **WHEN** a client retries a finalized claim-bound upload with the same capability and the same content
- **THEN** the server answers 200, runs no second merge and assigns no second serial

#### Scenario: Retry with changed content is refused
- **WHEN** a client retries a finalized claim-bound upload with the same capability and different content
- **THEN** the server gives the existing refusal and keeps the finalized version unchanged

### Requirement: JSON rendering upload takes no merge

The server SHALL keep the discard of the JSON rendering for `PUT /api/v2/json-state-uploads/{id}/{token}` and SHALL NOT run a merge on it.

#### Scenario: Rendering upload of a claim-bound version
- **WHEN** a client sends the JSON rendering for a claim-bound version
- **THEN** the server keeps only the sensitive value paths, discards the rest and runs no merge
