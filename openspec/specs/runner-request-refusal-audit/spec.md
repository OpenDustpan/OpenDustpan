# runner-request-refusal-audit Specification

## Purpose
A runner route can refuse a request before any handler runs: for the release of the sender or for the proof of the runner key. A join can fail for its token or its key. This capability covers the audit entry of each of these refusals. It does not cover the routes of a job session, which have their own entries, or the refusal of a job token.

## Requirements

### Requirement: A refused request of a runner is audited

When the server refuses a request on a runner-key route, the join route or a workspace claim route for its release, or a request on a runner-key route for the proof of its key, the server SHALL write a denied entry `runner.request.refused` in the installation scope with a fixed reason code. The status and the body of the answer SHALL NOT depend on the entry. The server SHALL write no entry for an error that comes from a client that closed the request.

#### Scenario: A refused release
- **WHEN** a request has no release header, a release that does not parse, or a release outside the skew
- **THEN** the entry has the reason `release` and the subject `unverified-caller`

#### Scenario: A proof that does not authenticate
- **WHEN** the proof header does not parse, names an unknown runner, or has the signature of another key
- **THEN** the answer is 401, and the entry has the reason `proof-header`, `runner-unknown` or `proof-key`
- **AND** the entry holds no runner ID, because the caller chose it

#### Scenario: A verified runner that may not work
- **WHEN** the proof verifies and the runner is retired, its key is expired, or the nonce was used before
- **THEN** the entry names the runner and has the reason `runner-retired`, `key-expired` or `nonce-replay`

#### Scenario: A store that fails
- **WHEN** the server cannot read the runner or keep the nonce
- **THEN** the answer is the one of the store error, and the entry has the reason `runner-store`

### Requirement: A refused join is audited

When the server refuses a join after the release check and the decode of the body, it SHALL write one denied entry `runner.join.refused` in the installation scope with a fixed reason code. The subject SHALL be the ID of the join token when the server knows the token, and `unverified-runner` if not. The entry SHALL NOT hold the join token or its hash.

#### Scenario: A guessed join token
- **WHEN** a caller joins with a token that the server does not know
- **THEN** the entry has the reason `token-unknown`

#### Scenario: A token that cannot be used
- **WHEN** a caller joins with a used or expired token, or with a token of another pool
- **THEN** the entry has the reason `token-used`, `token-expired` or `pool-mismatch`, and the ID of the token as its subject

#### Scenario: A key that does not match
- **WHEN** the signature of the join challenge is of another key
- **THEN** the entry has the reason `challenge`

### Requirement: A verified runner that acts outside its rights is audited

When a runner with a verified proof rotates to a key that the server refuses, or renews or releases a claim that another runner holds, the server SHALL write one denied entry with the runner ID as its subject. That runner MAY be late: its lease passed, and another runner took the operation. A claim that ended with no new holder SHALL NOT make an entry.

#### Scenario: The claim of another runner
- **WHEN** a runner renews or releases a claim that another runner holds
- **THEN** the answer is 409, and the entry `runner.claim.renew.refused` or `runner.claim.release.refused` has the reason `wrong-runner`

#### Scenario: A new key that does not prove itself
- **WHEN** the signature of the rotation challenge is of another key than the new key
- **THEN** the answer is 401, and the entry `runner.rotate.refused` has the reason `new-key-proof`

### Requirement: The entries of refused runner requests are bounded

The server SHALL limit the entries for each client and reason before a proof verified, and for each runner and reason after it. The reasons `runner-unknown` and `proof-key` SHALL count as one for the limit, so that the time of an answer does not tell whether a runner ID exists.

#### Scenario: A flood of one refusal
- **WHEN** one client sends 20 requests with no proof and then one with no release
- **THEN** the audit log holds one entry `proof-header` and one entry `release`

#### Scenario: Two clients
- **WHEN** two clients send a request with no proof
- **THEN** the audit log holds one entry `proof-header` for each client

#### Scenario: A guessed runner ID
- **WHEN** one client sends a proof with an unknown runner ID, and then one with a known runner ID and another key
- **THEN** the second request writes no entry of its own
