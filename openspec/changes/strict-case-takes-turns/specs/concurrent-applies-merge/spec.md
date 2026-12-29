## MODIFIED Requirements

### Requirement: Strict whole-unit cases

Where a strict whole-unit case applies to a run, the server SHALL hold the whole-unit lock for the run.

#### Scenario: Data source run holds lock
- **WHEN** a runner job whose stored plan reads a data source registers its claim while another claim is accepted
- **THEN** the server refuses the claim before the apply, keeps the job blocked and starts one new plan job automatically after release. Only a fresh claim and fresh approval for that plan permit its apply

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
