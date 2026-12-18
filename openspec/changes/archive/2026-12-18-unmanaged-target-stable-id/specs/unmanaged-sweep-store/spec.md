## ADDED Requirements

### Requirement: A sweep matches its target by stable ID

The store SHALL give each sweep target a stable ID when it creates the target, and SHALL store that ID with each sweep of the target. The store SHALL match a sweep to its target by this ID, never by the name of the target.

#### Scenario: A target made again takes over no sweep
- **WHEN** a person deletes a target that has a sweep and creates a target with the same name
- **THEN** a start on the new target does not return ErrScanBusy and the sweeps of the new target do not list the sweep of the old target

#### Scenario: An update keeps the ID
- **WHEN** a person updates a target
- **THEN** the stable ID of the target does not change

#### Scenario: A caller cannot choose the ID
- **WHEN** a caller starts a sweep with a target ID that it chose
- **THEN** the store stores the ID of the live target of that name

#### Scenario: The delete cancels the sweeps of that target only
- **WHEN** a person deletes a target
- **THEN** the store cancels the sweeps that did not end and have the ID of that target

#### Scenario: A sweep stays as history
- **WHEN** a person deletes a target and no live target has its name
- **THEN** the sweeps of the deleted target stay and the list of the sweeps of that name returns them
