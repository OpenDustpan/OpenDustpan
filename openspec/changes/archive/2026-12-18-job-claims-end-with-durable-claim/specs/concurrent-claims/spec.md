## ADDED Requirements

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
