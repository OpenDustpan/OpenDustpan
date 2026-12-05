## ADDED Requirements

### Requirement: Review unit on open

When a review request opens in a namespace with review units turned on, the server SHALL make one review unit for each source unit that the review request matches.

#### Scenario: Review request opens
- **WHEN** a review request opens on the repository and branch of the code location of a source unit, and review units are on
- **THEN** the server makes one review unit, stores the stable IDs of the source unit and the review request, and writes an audit entry

#### Scenario: Setting off
- **WHEN** a review request opens and review units are off
- **THEN** the server makes no review unit

### Requirement: No review unit for a fork

If the head repository of a review request is not the repository of the source unit, then the server SHALL make no review unit and SHALL write an audit entry with the reason fork-head.

#### Scenario: Fork review request
- **WHEN** a review request comes from a fork
- **THEN** no review unit is made and the audit entry has the reason fork-head

#### Scenario: Forge read fails
- **WHEN** the server cannot read the review request from the forge
- **THEN** no review unit is made and the audit entry has the reason forge-unavailable

### Requirement: Limit of open review units

When a namespace has 20 open review units, the server SHALL make no more review units and SHALL record the reason limit.

#### Scenario: Twenty-first review request
- **WHEN** a 21st review request opens in the namespace
- **THEN** no review unit is made and the reason is limit

### Requirement: Removal on close

When a review request closes or merges, the server SHALL remove its review units and SHALL write an audit entry for each removal.

#### Scenario: Close
- **WHEN** a review request closes
- **THEN** its review units are removed and each removal has an audit entry

#### Scenario: Removal fails
- **WHEN** the removal of a review unit fails
- **THEN** the review unit stays with the state removal-failed and the list of review units shows it

### Requirement: Plans of a review unit

When a push reaches a review request with a review unit, the server SHALL start a plan of the review unit through the job service with the source kind forge.

#### Scenario: Push plans the review unit
- **WHEN** a push reaches the review request
- **THEN** a plan of the review unit starts with the source kind forge, and with the default reviewRequestPlans.profiles it opens no profile
