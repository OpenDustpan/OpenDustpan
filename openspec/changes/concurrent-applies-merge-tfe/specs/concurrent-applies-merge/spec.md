## ADDED Requirements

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

#### Scenario: Refused upload has an audit entry
- **WHEN** the server refuses an upload with 403 because the capability is not valid, or because a retry of a finalized version does not match its upload receipt
- **THEN** the server writes one audit entry of the denial with the action `unit:write`, the object and the reason, and changes no state

### Requirement: JSON rendering upload takes no merge

The server SHALL keep the discard of the JSON rendering for `PUT /api/v2/json-state-uploads/{id}/{token}` and SHALL NOT run a merge on it.

#### Scenario: Rendering upload of a claim-bound version
- **WHEN** a client sends the JSON rendering for a claim-bound version
- **THEN** the server keeps only the sensitive value paths, discards the rest and runs no merge

### Requirement: Current state under a job credential

The server SHALL serve the accepted claim base to the authenticated job on its workspace and preserve the current version for callers without a claim.

#### Scenario: Another job commits
- **WHEN** another job commits after the plan and the first job reads current state
- **THEN** the first job receives its own base and a caller without a claim receives the latest version

#### Scenario: Verified refusal
- **WHEN** the server refuses a merge after capability verification
- **THEN** it records the holder, job and version once and returns 500 if the audit write fails

### Requirement: Client serial under an apply claim

When the job of a state version holds a live accepted apply claim on the workspace, the server SHALL compare the client serial with the last client serial of the same claim, and SHALL NOT compare it with the current serial. The last client serial SHALL be the serial that the client declared for the last committed upload under the claim. A direct write of the job of a strict claim SHALL raise the last client serial to its own serial, and a forced one SHALL set it. For the first upload of the claim, the server SHALL compare the client serial with the serial of the base of the claim. A client serial that is not higher SHALL fail with 422 `state-version.stale-serial`. The server SHALL check the serial at the create and again in the transaction that commits the merge, and SHALL record it in that transaction. The lineage check SHALL stay. A force upload SHALL skip the serial check. The server SHALL record each create or upload that it refuses for its client serial or for a missing base as a denial of `unit:write` in the audit log, and SHALL answer 500 when it cannot record it. Repeated refusals of one holder on one route in one limiter window MAY share one entry and a count. A write with no live claim SHALL keep the comparison with the current serial.

#### Scenario: Two overlapping applies with the same client serial
- **WHEN** two jobs with disjoint claims apply from the base of serial 4, and both create and upload a state version with serial 5
- **THEN** the server commits the first merge with serial 5 and the second merge with serial 6

#### Scenario: Replay under the claim
- **WHEN** a job creates a state version whose client serial is equal to or lower than the last client serial of its claim
- **THEN** the server answers 422 `state-version.stale-serial`, writes one audit entry of the denial and creates no state version

#### Scenario: First upload at the base serial
- **WHEN** the first upload of a claim has a client serial that is equal to or lower than the serial of the base
- **THEN** the server answers 422 `state-version.stale-serial`, writes one audit entry of the denial and creates no state version

#### Scenario: Create with no upload
- **WHEN** a job creates a state version, sends no upload for it, and creates another one with the same client serial
- **THEN** the server accepts the second create, because only a commit sets the last client serial

#### Scenario: Two pending versions with one client serial
- **WHEN** a job creates two state versions with one client serial under its claim and uploads both
- **THEN** the server commits one of them, refuses the other, writes one audit entry of the denial, and changes no state for the refused upload

#### Scenario: Server restart
- **WHEN** the server restarts between two uploads of one claim
- **THEN** the second upload is compared with the client serial of the first

#### Scenario: Ended claim
- **WHEN** a job whose claim ended creates a state version with a client serial that is not higher than the current serial
- **THEN** the server answers 422 `state-version.stale-serial`

#### Scenario: Missing base
- **WHEN** the first upload of a claim names a base that is not a finalized version of the workspace
- **THEN** the server answers 409 `state-version.base-superseded` at the create, writes one audit entry of the denial and changes no state

#### Scenario: Claim store fails
- **WHEN** the server cannot read the claims of the workspace at the create
- **THEN** the create fails and the server creates no state version

#### Scenario: Upload after a direct write under a strict claim
- **WHEN** the job of a strict claim writes its state directly, and then sends an upload with an equal or lower client serial
- **THEN** the server refuses the upload with 422 `state-version.stale-serial`, and the direct write stays the current version

#### Scenario: Direct write after an upload under a strict claim
- **WHEN** the job of a strict claim sends an upload, reads the current state again, and writes the next serial directly
- **THEN** the server compares the serial of the direct write with the current serial only, and stores the state

#### Scenario: Old direct write after an upload that skipped serials
- **WHEN** an upload under a strict claim has a client serial that is much higher than the serial of the server, and the job then writes an older state directly with a serial above the current serial
- **THEN** the server stores the older state as the current version, because it cannot tell this write from a write after a new read of the state

### Requirement: Declared serial of an upload under a claim

When the server merges an upload under an apply claim, the serial in the uploaded document SHALL be equal to the serial that the client declared at the create. A different serial, or a document with no valid serial, SHALL fail with 422 `state-version.invalid`. A force upload SHALL have no exception. An upload with no live claim SHALL keep its rule.

#### Scenario: Old document with a higher declared serial
- **WHEN** a job declares serial 7 under its claim and uploads a document with serial 5
- **THEN** the server answers 422 `state-version.invalid`, the message names both serials, the server writes one audit entry of the denial, and changes no state

#### Scenario: Document with no serial
- **WHEN** a job uploads a document with no valid serial under its claim
- **THEN** the server answers 422 `state-version.invalid` and changes no state
