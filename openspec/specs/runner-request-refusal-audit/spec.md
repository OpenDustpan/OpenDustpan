# runner-request-refusal-audit Specification

## Purpose
A runner route can refuse a request before any handler runs: for the release of the sender or for the proof of the runner key. A join can fail for its token or its key. This capability covers the audit entry of each of these refusals. It does not cover the routes of a job session, which have their own entries, or the refusal of a job token.

## Requirements

### Requirement: A refused request of a runner is audited

When the server refuses a request on a runner-key route, the join route or a workspace claim route for its release, or a request on a runner-key route for the proof of its key, the server SHALL write one denied entry `runner.request.refused` in the installation scope with a fixed reason code. The answer SHALL NOT depend on the entry.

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
- **WHEN** the server cannot read the runner
- **THEN** the answer is the one of the store error, and the entry has the reason `runner-store`

### Requirement: A refused join is audited

When the server refuses a join, it SHALL write one denied entry `runner.join.refused` in the installation scope with a fixed reason code and the subject `unverified-runner`. The entry SHALL NOT hold the join token or its hash.

#### Scenario: A guessed join token
- **WHEN** a caller joins with a token that the server does not know
- **THEN** the entry has the reason `token-unknown`

#### Scenario: A token that cannot be used
- **WHEN** a caller joins with a used or expired token, or with a token of another pool
- **THEN** the entry has the reason `token-used`, `token-expired` or `pool-mismatch`

#### Scenario: A key that does not match
- **WHEN** the signature of the join challenge is of another key
- **THEN** the entry has the reason `challenge`

### Requirement: The entries of refused runner requests are bounded

The server SHALL limit the entries for each client and reason before a proof verified, and for each runner and reason after it.

#### Scenario: A flood of one refusal
- **WHEN** one client sends 20 requests with no proof and then one with no release
- **THEN** the audit log holds one entry `proof-header` and one entry `release`
