## MODIFIED Requirements

### Requirement: Authorization and audit

When a principal publishes a provider or changes a signing key, the server SHALL require the publish grant on the namespace and write an audit entry. The registry service SHALL check the publish grant too, so that a caller of the service that skips the route cannot publish.

#### Scenario: Denied publish
- **WHEN** A principal without the publish grant attempts a publish or a key change.
- **THEN** The server answers 403 and writes an audit entry.

#### Scenario: Denied publish at the service
- **WHEN** The service gets a provider publish from a caller without the publish grant, with no route in front.
- **THEN** The service refuses the publish, reads and removes no staged file, stores no release and writes one denied entry in the installation scope.

#### Scenario: Publish to a namespace that does not exist at the service
- **WHEN** The service gets a provider publish for a namespace that does not exist, with no route in front.
- **THEN** The service gives the same refusal as for a caller without the publish grant, stores no release and writes one denied entry in the installation scope.

#### Scenario: Malformed publish body
- **WHEN** A principal with the publish grant sends a provider publish whose body is not valid JSON.
- **THEN** The server answers 400 and writes one denied entry with a fixed reason and no text of the body.

#### Scenario: Recorded publish
- **WHEN** A publish or a key change succeeds.
- **THEN** The audit log holds who published which address and version and when.
