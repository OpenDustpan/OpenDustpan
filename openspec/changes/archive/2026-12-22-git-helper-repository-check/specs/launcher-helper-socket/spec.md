## MODIFIED Requirements

### Requirement: Each helper request is checked at the boundary

The launcher SHALL read one request line of at most `MaxHelperRequest` bytes, across any number of writes. It SHALL refuse an unknown field, a kind other than `opentofu` and `git`, a host that `helper.ValidHost` refuses, a path in a request of the kind `opentofu`, and a path together with the mark of a path that is not valid. A refused request SHALL close the connection with no bytes and count a denial with the reason `request`.

#### Scenario: An unknown kind

- **WHEN** the step user sends a request with the kind `ssh`
- **THEN** the launcher closes the connection with no answer and counts one denial with the reason `request`

#### Scenario: A request line in three writes

- **WHEN** the step user sends a valid request line in three writes
- **THEN** the launcher answers the request

#### Scenario: A path in a request of OpenTofu

- **WHEN** the step user sends a request with the kind `opentofu` and a path
- **THEN** the launcher closes the connection with no answer and counts one denial with the reason `request`

#### Scenario: The longest git request

- **WHEN** the step user sends a git request with the longest host and the longest repository
- **THEN** the request line has at most `MaxHelperRequest` bytes, and the launcher answers it
