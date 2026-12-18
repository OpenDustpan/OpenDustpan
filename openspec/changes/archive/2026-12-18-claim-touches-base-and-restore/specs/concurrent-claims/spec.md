## MODIFIED Requirements

### Requirement: Reject touched stale base

When a later state version touched an address of the claim after its base, the server SHALL answer 422 and store no claim. A touch is after the base when it names another version than the base and its serial is not below the serial of the base. A touch at or before the base SHALL NOT refuse the claim. After a restore, the server SHALL count the current state version of each workspace as a touch of every address.

#### Scenario: Touched base rejected
- **WHEN** a later version touched an address of the claim after its base
- **THEN** the server answers 422 with the touching version and stores no claim

#### Scenario: Untouched older base accepted
- **WHEN** no later version touched an address of a disjoint claim on an older base
- **THEN** the server stores the claim as accepted

#### Scenario: Touch in the base accepted
- **WHEN** the only touch of an address of the claim is of the base or of a version with a lower serial
- **THEN** the server stores the claim as accepted

#### Scenario: Two versions of one serial
- **WHEN** another version with the serial of the base touched an address of the claim
- **THEN** the server answers 422 with that version and stores no claim

#### Scenario: Base before a restore
- **WHEN** a claim names a base with a lower serial than the current state version after a restore
- **THEN** the server answers 422 with the current state version and stores no claim

#### Scenario: Current version after a restore
- **WHEN** a claim names the current state version after a restore
- **THEN** the server stores the claim as accepted

#### Scenario: Damaged touch fails closed
- **WHEN** the store holds a touch row with no address, null addresses, or a touch of every address that names an address
- **THEN** the registration fails and the server stores no claim
