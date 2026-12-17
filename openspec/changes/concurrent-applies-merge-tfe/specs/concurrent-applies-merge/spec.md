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
