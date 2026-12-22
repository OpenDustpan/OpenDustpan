## ADDED Requirements

### Requirement: Create-only writes

When a `PUT` of a gate, an access limit, an approval rule or an approval default has the header `If-None-Match: *`, the server SHALL make the object only if it does not exist. The server SHALL check this in the transaction of the write. The server SHALL refuse each other value of the header, and the header together with `If-Match`.

#### Scenario: The object does not exist
- **WHEN** a manager sends a create-only put of an ID that the scope does not hold
- **THEN** the server stores the object with version 1

#### Scenario: The object exists
- **WHEN** a manager sends a create-only put of an ID that the scope holds
- **THEN** the server answers 412 with code gate.object-exists and the object does not change

#### Scenario: Another request makes the object first
- **WHEN** another request makes the object after the server read that it does not exist
- **THEN** the transaction of the write refuses the put, and the server answers 412 with code gate.object-exists

#### Scenario: Unclear precondition
- **WHEN** a manager sends `If-None-Match` with a version, with more than one value, or together with `If-Match`
- **THEN** the server answers 400 with code request.if-none-match-invalid and stores nothing
