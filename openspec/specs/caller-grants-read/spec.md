# caller-grants-read Specification

## Purpose
The caller-grants read serves the page "My grants": the current grants of the caller, direct and through each group. This capability covers how a store adapter reads and maps one page of those grants and checks each stored membership. It does not cover the access-review export or the authorization decision.

## Requirements

### Requirement: The caller-grants page maps its rows without a copy

A store adapter SHALL map each row of a caller-grants page to the domain row once, with no copy of the page into a second row type. It SHALL check the membership source of each row through a group, and SHALL fail the page with `access.ErrStoredSource` for an unknown source.

#### Scenario: Page of grants through groups
- **WHEN** a caller with grants through 75 groups reads the first page of their grants
- **THEN** each row through a group carries its membership source, source ID and suspended flag, as before

#### Scenario: Unknown stored source
- **WHEN** a row of the page has a membership source that the server does not know
- **THEN** the read fails with `access.ErrStoredSource` and returns no page
