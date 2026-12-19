## ADDED Requirements

### Requirement: Address check before the lookup

The server SHALL check the client address against the IP allowlist of the namespace in the path before it reads the object of the request, on each authorized route of the tool-neutral APIs, and SHALL answer a refused address with the same 403 for an object that exists and for one that does not exist.

#### Scenario: Unknown object from a refused address
- **WHEN** a signed-in caller from an address outside the allowlist of namespace `acme` reads an object of `acme` that does not exist
- **THEN** the server answers 403 with `access.ip-not-allowed` and writes one audit entry

#### Scenario: Known object from a refused address
- **WHEN** the same caller reads an object of `acme` that exists
- **THEN** the server answers the same 403

#### Scenario: Caller with no read on the namespace
- **WHEN** a signed-in caller with a grant on a collection or a unit of `acme` only, and no read on `acme`, reads an object of `acme` from an address outside the allowlist of `acme`
- **THEN** the server answers the same 403 for an object that exists and for one that does not exist, before it reads the object
