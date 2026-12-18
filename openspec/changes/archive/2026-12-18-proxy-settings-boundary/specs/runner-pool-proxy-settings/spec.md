## ADDED Requirements

### Requirement: Refuse text that a decode would change

The server SHALL refuse a save whose body has a byte that is not valid UTF-8 or a lone surrogate escape. It SHALL answer 400 and SHALL NOT change the input or save any part of it.

#### Scenario: Invalid UTF-8 in the credential
- **WHEN** a save holds an invalid UTF-8 byte in the password
- **THEN** the server answers 400, changes nothing and the answer does not repeat the body

### Requirement: Limit the upstream host

The server SHALL accept an upstream host only when it is an IP address that an allowed range opens, or a DNS name of at most 253 characters with labels of 1 to 63 letters, digits and hyphens that do not start or end with a hyphen. One trailing dot is allowed. The server SHALL refuse a DNS name whose last label is a number in decimal or with a 0x prefix, because a resolver can read it as an IPv4 address. The server SHALL accept a port only from 1 to 65535. The server SHALL accept an upstream URL of at most 2048 bytes. The field error SHALL NOT repeat the value.

#### Scenario: Host that is not a DNS name
- **WHEN** a save holds a host with an underscore, an empty label, a label over 63 characters, more than 253 characters or a last label that is a number, or a port outside 1 to 65535
- **THEN** the server answers 400 with a field error for `upstreamProxy` and changes nothing

### Requirement: Audit a refused save

The server SHALL write one denied audit entry for each save that a check refuses. The entry SHALL name the field from a fixed list and SHALL NOT hold a value of the request.

#### Scenario: Refused save
- **WHEN** a save is refused because of the upstream host
- **THEN** the audit log has one entry with the outcome denied and the field `upstreamProxy`, and it holds no part of the host
