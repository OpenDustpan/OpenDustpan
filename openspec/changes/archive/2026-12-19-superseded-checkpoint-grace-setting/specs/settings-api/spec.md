## ADDED Requirements

### Requirement: Grace period of superseded checkpoint blobs

The installation SHALL declare the setting `stack.supersededGraceMinutes`: a whole number of minutes from 60 to 10080, default 60, held by the database layer and applied live. The sweep of superseded checkpoint blobs SHALL delete a marked blob only when its mark is older than the effective value. A change to a shorter period SHALL count as a change that reduces security. The sweep SHALL delete nothing when it cannot read the value or when the value is outside the bounds.

#### Scenario: Read the default
- **WHEN** an administrator reads the installation settings and no layer sets the key
- **THEN** `stack.supersededGraceMinutes` answers 60 with the source default

#### Scenario: Refuse a value outside the bounds
- **WHEN** an administrator patches the key to 59
- **THEN** the server answers 400 `settings.value-invalid` and the value stays

#### Scenario: A longer grace keeps a mark
- **WHEN** the setting is 180 and a mark is 120 minutes old
- **THEN** the sweep keeps the mark and the blob, and deletes them once the mark is older than 180 minutes

#### Scenario: A grace that the sweep cannot read
- **WHEN** the read of the setting fails
- **THEN** the sweep deletes nothing and returns the error
