## MODIFIED Requirements

### Requirement: Reject touched stale base

When a later state version touched an address of the claim after its base, the server SHALL answer 422 and store no claim. A touch is after the base when it names another version that was not finalized before the base. The server SHALL order versions by finalize time, never by serial. A touch at or before the base SHALL NOT refuse the claim. After a restore, the server SHALL count the current version of each workspace as a touch of every address, at its latest finalize time.

#### Scenario: Touched base rejected
- **WHEN** a later version touched an address of the claim after its base
- **THEN** the server answers 422 with the touching version and stores no claim

#### Scenario: Untouched older base accepted
- **WHEN** no later version touched an address of a disjoint claim on an older base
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
