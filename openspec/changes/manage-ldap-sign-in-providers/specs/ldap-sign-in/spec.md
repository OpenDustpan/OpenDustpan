## MODIFIED Requirements

### Requirement: Plain connections are refused unless an operator opts in

The server MUST refuse an LDAP connection with no TLS to a host that is not a loopback
IP address, unless `egress.allowPlainConnections` is on. The server MUST read the
setting at each sign-in.

#### Scenario: Opt-in off
- **WHEN** the provider URL is `ldap://` to a non-loopback host and the setting is off
- **THEN** the answer is `503 sign-in.unavailable` with a text that names no cause, and the audit entry names the cause and the setting

#### Scenario: Opt-in turned on, then off
- **WHEN** the setting is turned on and then off between two sign-ins
- **THEN** the first sign-in succeeds and the second is refused
