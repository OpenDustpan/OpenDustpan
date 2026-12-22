## ADDED Requirements

### Requirement: The caller-grants page maps its rows without a copy

A store adapter SHALL map each row of a caller-grants page to the domain row once, with no copy of the page into a second row type. It SHALL check the membership source of each row through a group, and SHALL fail the page with `access.ErrStoredSource` for an unknown source.

#### Scenario: Page of grants through groups
- **WHEN** a caller with grants through 75 groups reads the first page of their grants
- **THEN** each row through a group carries its membership source, source ID and suspended flag, as before

#### Scenario: Unknown stored source
- **WHEN** a row of the page has a membership source that the server does not know
- **THEN** the read fails with `access.ErrStoredSource` and returns no page
