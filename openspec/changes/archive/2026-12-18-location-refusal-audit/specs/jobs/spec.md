## ADDED Requirements

### Requirement: A refused code location writes a denial entry

The server SHALL write a denied audit entry when a job start or a drift check start names a code location whose repository the server refuses. The entry SHALL name the caller, the action `unit:run-plan`, the unit of the request and the reason "the repository of the code location is not valid". The entry SHALL NOT hold the repository. The answer SHALL stay 400 with the code `job.invalid`, and the job service SHALL NOT get the request.

#### Scenario: Repository with credentials
- **WHEN** a caller starts a job or a drift check with a repository URL that holds a user name or a password
- **THEN** the server answers 400 `job.invalid` and writes one denied entry with the fixed reason and without the URL

#### Scenario: Repository with an address as its host
- **WHEN** a caller starts a job or a drift check with an https repository URL whose host is an IP address, a number or `localhost`
- **THEN** the server answers 400 `job.invalid` and writes one denied entry with the fixed reason and without the URL
