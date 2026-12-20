# object-context-api Specification

## Purpose
The context API lets a person or an agent set and read the owners, the on-call text, the summary, the runbook and the links of a namespace, a collection and a unit. A unit reads the values that it does not set from its collection and its namespace. This capability covers the routes, their actions and how a route finds its object. It does not cover the sections of the context document other than `context`.

## Requirements

### Requirement: A collection has context routes

The server SHALL serve `GET`, `PATCH` and `DELETE /api/dustpan/v1/namespaces/{namespace}/collections/{collection}/context`. The `GET` SHALL need `namespace:read` and `collection:read` on the collection. The `PATCH` and the `DELETE` SHALL also need `collection:set-context` on the collection.

#### Scenario: set, read and clear
- **WHEN** a maintainer sends `PATCH` with `{"owners":["group:payments"]}`, then `GET`, then `DELETE`
- **THEN** the answers are `200` with the owners, `200` with the context document, and `204`

#### Scenario: a unit inherits the owners of its collection
- **WHEN** the collection of a unit has owners and the unit has none
- **THEN** the context document of the unit resolves the owners from the object `collection`

#### Scenario: a caller without the set action
- **WHEN** a caller that holds `collection:read` but not `collection:set-context` sends `PATCH`
- **THEN** the answer is `403`, nothing is written, and the audit log holds a denied entry with the action `collection:set-context`

### Requirement: The route finds the collection by its stable ID

The route SHALL resolve the collection of the path before any authorization check, and SHALL give the authorizer the stable ID of the collection. A name that is not valid SHALL never reach the store. An unknown collection, a row of another namespace or name, and a row without a valid stable ID SHALL answer `404 context.object-not-found`.

#### Scenario: a hostile name
- **WHEN** the path holds a collection name with a control character, a leading space or more than 40 characters
- **THEN** the answer is `404 context.object-not-found` and the store gets no read

#### Scenario: a damaged row
- **WHEN** the store answers a row of another namespace for the name
- **THEN** the answer is `404 context.object-not-found` and nothing is written
