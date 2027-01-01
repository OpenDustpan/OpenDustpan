# runner-session-exchange Specification

## Purpose
A launcher or a proxy exchanges a handoff token for a job session. This capability covers which checks come before the server keeps the nonce of the proof. It does not cover the proof or the session itself.

## Requirements

### Requirement: Only a live handoff token keeps a nonce

The session exchange SHALL keep a nonce only for a handoff token that may open a session of the kind of the route.

#### Scenario: A made-up token
- **WHEN** A caller sends an exchange with a well-formed handoff token that the server does not know and a valid proof of a new key.
- **THEN** The server refuses the exchange and keeps no nonce row.

#### Scenario: A live token
- **WHEN** A runner sends an exchange with a live handoff token.
- **THEN** The server keeps one nonce row and opens the session.

### Requirement: The assignment of an apply phase names its plan

The session exchange of an apply phase right after a plan phase SHALL answer an
assignment whose `plan` holds the ID of the plan that this plan phase stored,
and the kind, size and SHA-256 of each part. The server SHALL take the plan from
the job of the claim and SHALL NOT read a plan from the request. The assignment
of a plan phase, of a sweep, and of an apply phase with no plan phase right
before it SHALL have no `plan`.

Before it sends the plan, and before each read of a part, the server SHALL check
that the job is the job of the claim, that its unit is in the namespace of the
pool of the runner, and that the phase belongs to the operation of the session,
and SHALL answer 409 `claim-lost` otherwise. It SHALL check the stored plan with
an allowlist (it exists, it is not redacted, its ID, the kind, size and hash of
each part, one part `plan-apply`) and SHALL answer 409 `plan-stale` otherwise.
Each refusal SHALL write one denied `runner.session.refused` entry that holds a
reason code and no text of the stored plan.

#### Scenario: An apply phase after a stored plan
- **WHEN** a launcher exchanges the handoff token of an apply phase whose job stored a plan with two parts
- **THEN** the assignment names the plan ID and the kind, size and SHA-256 of both parts

#### Scenario: An apply phase with no stored plan
- **WHEN** a launcher exchanges the handoff token of an apply phase whose plan phase stored no plan
- **THEN** the answer is 409 `plan-stale`, and one denied entry holds the reason `no-plan`

#### Scenario: A stored plan that is not valid
- **WHEN** the stored plan of the job has a hash that is not lowercase hex, or no part `plan-apply`
- **THEN** the exchange and the read of a part answer 409 `plan-stale`, send no hash, and one denied entry holds the reason `plan-invalid`

#### Scenario: A job that is not bound to the claim
- **WHEN** the job of the claim is in another namespace than the pool, or its phase names another operation
- **THEN** the answer is 409 `claim-lost`, and one denied entry holds the reason code

#### Scenario: A plan phase after an earlier plan
- **WHEN** a job has the phases plan, apply and plan, and the first plan phase stored a plan
- **THEN** the assignment of the second plan phase has no plan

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

#### Scenario: Both causes in one window
- **WHEN** one runner sends a stale proof and then a repeated proof in one window of the denial limiter
- **THEN** one denied entry holds the reason `proof-stale`, and one holds the reason `nonce-replay`

### Requirement: A claim has a limit of handoff requests

Each instance SHALL accept at most 2 handoff requests in one second for one claim
and one kind of session. It SHALL refuse the next one with 429 `rate-limited`
before it writes a token or an entry of a replacement, and SHALL write a denied
entry with the action `runner.handoff.refused`.

#### Scenario: Many requests for one claim
- **WHEN** a runner sends 50 handoff requests for one claim in one second
- **THEN** 2 requests get a token, and one entry `handoff-replaced` exists
- **AND** each other request gets 429, and the token of the second request stays valid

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
- **AND** the earlier token still opens a session
