## ADDED Requirements

### Requirement: A proof works one time for each difference between the clocks

On the paths that need a nonce, the server SHALL decide on the clock of the
database when the nonce of a proof ends. It SHALL refuse a proof after that time
with 401 `bad-proof`. The clock of an instance SHALL NOT let a proof work twice.

#### Scenario: An instance that is ahead
- **WHEN** an instance whose clock is 10 minutes ahead handles a request, and a caller then repeats an earlier proof on another instance
- **THEN** the answer is 401 `bad-proof`, and one denied entry holds the reason `nonce-replay`

#### Scenario: An instance that is behind
- **WHEN** a caller sends a proof from 10 minutes ago to an instance whose clock is 10 minutes behind
- **THEN** the answer is 401 `bad-proof`, and one denied entry holds the reason `proof-stale`

### Requirement: A replaced handoff token has a record

The server SHALL write one entry `handoff-replaced` when a new handoff token makes
an earlier token of the claim void. The entry SHALL name the runner, the
operation, the kind of the session, and the state and the expiry of the earlier
token. It SHALL NOT hold a token or its hash.

#### Scenario: The earlier token was good
- **WHEN** a runner asks for a second handoff token before the first one expired
- **THEN** one entry holds the state `good`

#### Scenario: The earlier token had expired
- **WHEN** a runner asks for a second handoff token after the first one expired
- **THEN** one entry holds the state `expired`

#### Scenario: The entry cannot be written
- **WHEN** the audit log refuses the entry
- **THEN** the answer is an error with no handoff token
