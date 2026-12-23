# concurrent-applies-merge Specification

## Purpose
A job reads the state version named by its claim. The server merges disjoint changes and refuses uploads that conflict with another claim or require a whole-unit update.

## Requirements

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

#### Scenario: Two snapshots of one apply
- **WHEN** an attempt of a job uploads state under its claim and then uploads a new state that changes a claimed instance again
- **THEN** the server merges both uploads, and the state holds the instance of the later upload

#### Scenario: Another job commits between two snapshots
- **WHEN** a job with a disjoint claim commits between two uploads of one attempt
- **THEN** the server merges the later upload and keeps the changes of the other job

#### Scenario: Another writer changes the claimed instance after a snapshot
- **WHEN** a claimed instance of the current state differs from its form in the last version that the attempt committed under the claim
- **AND** a later upload of the attempt changes that instance
- **THEN** the server refuses the upload with instance-conflict and keeps the current state unchanged

#### Scenario: Another attempt made the first snapshot
- **WHEN** a new attempt of the job uploads a change of an instance that an earlier attempt changed after the base of the claim
- **THEN** the server refuses the upload with instance-conflict, because the new attempt does not know that change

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

#### Scenario: Claim on another workspace is not used
- **WHEN** the job of a version holds a claim only on another workspace
- **THEN** the server does not use that claim, does not merge against its base, writes no touch on it, and takes the plain upload path with its existing checks

### Requirement: Superseded base

If an upload under a claim names a base older than the current state version, then the server SHALL refuse the upload when its instance set intersects a later change.

#### Scenario: Superseded base is refused
- **WHEN** an upload names a base serial below the current serial with a changed instance in its set
- **THEN** the server refuses the upload with base-superseded and creates no state version

### Requirement: Empty upload

If the first upload of an attempt under a claim holds no resource instance change, then the server SHALL reject the upload without creating a state version.

#### Scenario: Empty upload creates nothing
- **WHEN** an upload under a claim holds no resource instance change, and the attempt committed no version under the claim before
- **THEN** the server rejects the upload without creating a state version

#### Scenario: Later snapshot with no change
- **WHEN** an attempt uploads the state that it already stored under the claim
- **THEN** the server stores the upload as a new version and refuses nothing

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
- **WHEN** a state version with no origin job is uploaded while an accepted claim of a runner job is live on the workspace
- **THEN** the upload fails with ErrWholeUnitLocked, the server answers 423 whole-unit-locked, and nothing is written

#### Scenario: Locked upload without a claim keeps the existing path
- **WHEN** a job that holds the workspace lock and has no claim on the workspace uploads state
- **THEN** the upload takes the existing upload path, and the lock ID of the version does not select the merge

#### Scenario: Claim ends before the commit
- **WHEN** the claim of a merge ends after the claim lookup and before the commit transaction
- **THEN** the commit transaction finds no live claim, the upload fails with ErrClaimEnded, and nothing is written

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

#### Scenario: Touch cannot be recorded
- **WHEN** the store cannot record the touch of a merge
- **THEN** the server commits no version, and the same upload again commits the version with its touch

#### Scenario: Job token with no attempt
- **WHEN** a job token writes state and the authentication bound no attempt of that job to the request
- **THEN** the server answers 403, stores no version and writes a denied audit entry

### Requirement: Claim-bound upload retry

When a client retries a finalized claim-bound upload with the same capability and the same content, the server SHALL answer 200 with no second merge and no second serial, and SHALL return the merged result stored at finalize.

The server SHALL compare a retry with the MD5 and the size of the bytes of the finalized upload. The server SHALL keep these values apart from the digest of the stored merged state. The server SHALL refuse each retry of a version that has no upload record.

#### Scenario: Retry with same content answers 200
- **WHEN** a client retries a finalized claim-bound upload with the same capability and the same content
- **THEN** the server answers 200, runs no second merge and assigns no second serial

#### Scenario: Retry with changed content is refused
- **WHEN** a client retries a finalized claim-bound upload with the same capability and different content
- **THEN** the server gives the existing refusal and keeps the finalized version unchanged

#### Scenario: Retry of a version with no upload record gets the refusal
- **WHEN** a client sends a retry with the capability of a finalized version that has no upload record, such as a restored version
- **THEN** the server gives the existing refusal, compares the retry with no other digest, and keeps the version unchanged

#### Scenario: Stored merged state is still verified on read
- **WHEN** the server reads the stored content of a merged version
- **AND** the stored bytes do not match the MD5 and the size of the merged state
- **THEN** the server fails the read with a stored-content mismatch and returns no state
