## ADDED Requirements

### Requirement: Preview a switch of fresh authentication

The server SHALL make the numbers of affected requirements and distinct units available before a change to freshAuthEnabled. The Console SHALL show both in the confirmation dialog.

#### Scenario: Two requirements on one unit
- **GIVEN** two requirements of one unit that change behaviour and an unaffected second unit
- **WHEN** an administrator previews the switch
- **THEN** the dialog shows two affected requirements and one affected unit
- **AND** cancellation leaves the settings unchanged

#### Scenario: A stale revision
- **WHEN** a caller sends a patch with an obsolete settings revision after preview
- **THEN** the server refuses the write with 412 and sends no notice for that attempt
