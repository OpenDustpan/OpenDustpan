# job-token-routes Specification

## Purpose
A job token reaches only the routes that a run needs, so code of a plan that nobody approved cannot read or change anything else.

## Requirements

### Requirement: A fixed list of routes for a job token

The system MUST refuse a job token on each route that is not on the fixed list of routes for a job token, before the route does any work. The answer MUST be 403 with the code `access.denied`, and its text MUST name the refused route and the page that lists the routes. The system MUST write an audit entry with the outcome `denied` that names the route and does not hold the path. The system MAY join equal refusals of one window into one entry, and MUST NOT join refusals on different routes, up to the bound of the limiter for each principal.

#### Scenario: A route off the list

- **WHEN** a job token sends a request to a route off the list, and its starter may use the route
- **THEN** the server answers 403 with the page of the list and writes a denied entry with the route

#### Scenario: A route of a CLI

- **WHEN** the Pulumi CLI or OpenTofu runs in a job with the job token
- **THEN** the list refuses none of its requests that the run needs

#### Scenario: A person

- **WHEN** a person sends the same request with a token of their own
- **THEN** the list does not apply

### Requirement: A decision for each route

The project MUST have a test that fails for each route which a job token can use by its actions, and which is neither on the list nor refused with a reason.

#### Scenario: A new route

- **WHEN** a change adds a route that needs only `unit:read` and makes no decision about a job token
- **THEN** the test fails and names the route

#### Scenario: A new action of a job token

- **WHEN** a change adds an action to the list of actions of a job token, and this action opens a route with no decision
- **THEN** the test fails and names each such route

### Requirement: The document of the own job

The system MUST let a job token read the document of its own job. The document MUST NOT hold a login, a group of approvers, a comment, or a reason that a person wrote. Its list of refusals MUST be empty, because a refusal names another runner. The system MUST answer the 404 of an unknown job for each other job, and write a denied audit entry.

#### Scenario: The own job

- **WHEN** a job token reads its own job
- **THEN** the answer has the state and the token limit, and no name of a person

#### Scenario: Another job of the same unit

- **WHEN** a job token reads another job of the same unit
- **THEN** the server answers 404 and writes a denied entry
