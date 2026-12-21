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

#### Scenario: Local wrapper
- **WHEN** the local wrapper registers a claim with no runner job
- **THEN** the server reads no plan and the claim is not strict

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

#### Scenario: New job after the end
- **WHEN** the claim of A ended and a new job registers a strict claim on the current state version
- **THEN** the server accepts the claim

### Requirement: Strict claim uses the current base

When the base of a strict claim is not the current state version, the server SHALL answer 422 and store no claim.

#### Scenario: Older base
- **WHEN** a strict claim names an older state version, and no later version touched its addresses
- **THEN** the server answers 422 and stores no claim

### Requirement: Strict upload commits the whole document

When a job uploads state under a live strict claim, the server SHALL store the uploaded document with the serial of the current state version plus 1. The server SHALL refuse an upload that changes a managed resource instance outside the claim.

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

While a strict claim is accepted, the server SHALL answer 423 to a state write that is not under that claim.

#### Scenario: Direct write
- **WHEN** a direct write arrives while a strict claim is accepted
- **THEN** the answer is 423 with the holder and the case
