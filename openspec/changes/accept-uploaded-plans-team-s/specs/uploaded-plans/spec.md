## ADDED Requirements

### Requirement: Upload a plan

When an eligible actor uploads a verified pair for one authorized unit, the server SHALL follow the upload contract in design.md and publish exactly one change order with weaker uploaded evidence.

#### Scenario: Upload makes a marked change order
- **WHEN** a team uploads a valid display and saved plan
- **THEN** the server returns 201 with one in-review revision bound to the uploader, unit, plan ID, both measured hashes and current state, with no job or approval

#### Scenario: Access precedes protected reads
- **WHEN** a caller can read the unit and author an order but lacks unit:run-plan
- **THEN** the server returns 403 upload.plan-required before reading state, replay data or the body and records one scoped denial

#### Scenario: Reject each invalid part
- **WHEN** either part exceeds the cap or fails its own digest check
- **THEN** the server returns 413 upload.too-large or 422 upload.digest respectively and publishes nothing

#### Scenario: Verify mode independently
- **WHEN** a matching pair of hashes covers a saved plan whose mode cannot be verified
- **THEN** the server returns 422 upload.unverified even if the display shows no deletions

#### Scenario: State changes during upload
- **WHEN** a state write restores identical bytes before publication
- **THEN** the server returns 409 upload.conflict and publishes neither the order nor the plan

#### Scenario: Retry after a lost response
- **WHEN** the same authorized principal resends the same frame and key on the same path within retention after commit
- **THEN** the server replays the original 201 with no second order or creation audit

#### Scenario: Publication fails
- **WHEN** completion fails before commit after staging both parts
- **THEN** the server returns 503 upload.unavailable-service, rolls back the entire publication and reclaims only abandoned objects

### Requirement: Bind apply to hash

When an apply opens its apply claim through the local wrapper with the launcher token for a unit with an approved uploaded plan, the server SHALL refuse to open the claim unless the presented hash equals the approved plan hash (ADR 378 decision 3).

#### Scenario: Different hash is refused
- **WHEN** the apply claim presents another hash
- **THEN** the server refuses to open the claim and names the change order

#### Scenario: Same hash passes
- **WHEN** the apply claim presents the approved hash
- **THEN** the claim opens

### Requirement: Stale uploaded plan

When a state write to the unit happens after the upload, the server SHALL treat the uploaded plan as stale and fail the apply with 409 (ADR 378 decision 2).

#### Scenario: Stale plan is refused
- **WHEN** a state write follows the upload and the apply opens its claim
- **THEN** the server fails with 409 and tells the person to upload the current plan

### Requirement: No self-approval and no destroy upload

The server SHALL refuse the approval by the uploader and SHALL refuse an uploaded destroy plan (ADR 378 decision 4).

#### Scenario: Uploader approves
- **WHEN** the person who uploaded the plan approves it
- **THEN** the server refuses the approval
