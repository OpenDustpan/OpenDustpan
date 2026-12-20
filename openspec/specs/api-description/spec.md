# api-description Specification

## Purpose
This capability covers the version of the API description before the first tag. A test in the apidesc package keeps `DocumentVersion`, info.version and the version line of openapi.pin at one fixed value, and `make check` runs it. It also covers the access-review export, which the description holds under the tag `access-review`. It does not cover the rest of the content of the description or the checksum line of openapi.pin, which change with the description.

## Requirements

### Requirement: The version of the API description stays fixed before the first tag

`make pin-frozen` SHALL fail when `DocumentVersion`, info.version of the API description or the version line of openapi.pin differs from `0.36.0` before the first tag.

#### Scenario: Values unchanged
- **WHEN** a pull request leaves the three values at `0.36.0`
- **THEN** `make pin-frozen` passes

#### Scenario: Version raised
- **WHEN** a pull request changes info.version to `0.37.0` before the first tag
- **THEN** `make pin-frozen` fails and says that the first release sets the values

### Requirement: The access-review export is in the API description

The server SHALL serve the access-review export routes under `/api/dustpan/v1/`, and the API description SHALL hold each of them with its operation ID, its action and object kind, its query parameters and the schema of a page. The server SHALL keep no alias at the old `/api/server/` paths.

#### Scenario: A client finds the export
- **WHEN** a client reads `GET /api/dustpan/v1/openapi.json`
- **THEN** the description holds the five access-review routes under the tag `access-review`, and the generated clients have one method for each

#### Scenario: Old path
- **WHEN** a client sends `GET /api/server/access-review`
- **THEN** the server answers 404

#### Scenario: A served route that the description lacks
- **WHEN** a route is served under `/api/dustpan/v1/` and the description does not have it
- **THEN** `TestEveryRouteHasOneClass` fails
