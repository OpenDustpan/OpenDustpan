## MODIFIED Requirements

### Requirement: The summary shows what the plan leaves open
The server SHALL show each value that the plan leaves unknown as `unknown`, before the other values of its change, and SHALL count them for the change and for the plan before it applies a limit. When the server also masks such a value, the answer SHALL give the reason of the mask, and SHALL say whether the plan holds a part of the value that the answer does not show. A null, an empty object or list, and a text with an unknown part do not count as such a part.

#### Scenario: A secret that the plan does not hold
- **GIVEN** a Pulumi preview with `[secret]` for one input
- **WHEN** a developer reads the summary
- **THEN** the input is listed as `masked` with the reason `not-stored`, also when both sides have the same text

#### Scenario: More values than the limit
- **GIVEN** a change with 300 known values and 1 unknown value
- **WHEN** a developer reads the summary
- **THEN** the first value is `unknown`, `unknownValues` is 1 and `valuesOmitted` is 101

#### Scenario: A sensitive object with an unknown part
- **GIVEN** a plan with a sensitive object, of which one field has a value and one field is unknown
- **WHEN** a developer reads the summary
- **THEN** the object is `unknown` with the reason `sensitive`, `hiddenPart` is true, and the answer holds no key and no value of the object

#### Scenario: A sensitive value that is unknown in full
- **GIVEN** a plan with a sensitive value that the tool knows only after the apply
- **WHEN** a developer reads the summary
- **THEN** the value is `unknown` with the reason `sensitive`, and `hiddenPart` is missing
