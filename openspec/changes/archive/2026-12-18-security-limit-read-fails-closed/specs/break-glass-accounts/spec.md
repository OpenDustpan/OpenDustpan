## ADDED Requirements

### Requirement: session-limit-read-fails-closed

When the server cannot read a valid limit of a break-glass session, it SHALL refuse each break-glass session and each break-glass sign-in, SHALL NOT use the default limit in place of the value, and SHALL write one ERROR log line and one audit entry of the failed read.

#### Scenario: Reader error refuses the session
- **WHEN** a break-glass session authenticates and the read of `session.breakGlassMaxLength` fails
- **THEN** the server refuses the session with 401, writes one ERROR log line, and writes one audit entry in the scope `@server` with the action `session:break-glass-limit-unread`, the object `setting:session.breakGlassMaxLength`, the kind `security` and the outcome `failure`

#### Scenario: Value outside the bounds refuses the session
- **WHEN** the reader answers a value below 5 minutes, above 12 hours or not in whole seconds
- **THEN** the server refuses the session and writes the same records

#### Scenario: Sign-in with an unread limit
- **WHEN** a break-glass account signs in with a passkey and the limit cannot be read
- **THEN** the server answers 503 with the code `break-glass.limit-unavailable` and sets no session cookie

#### Scenario: Other people are not refused
- **WHEN** the limit cannot be read and a person who is not a break-glass account uses a session
- **THEN** the server does not read the limit and does not refuse the session
