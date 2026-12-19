## ADDED Requirements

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
