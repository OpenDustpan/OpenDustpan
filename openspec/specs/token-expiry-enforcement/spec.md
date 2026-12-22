# token-expiry-enforcement Specification

## Purpose
A client that sends an ended access token gets the same 401 as for an unknown token, and the audit log gives the reason to an administrator. This spec covers the refusal, its audit entry, the status filter of the own token list, and the rotation overlap. It does not cover the warnings before the expiry or the change of the token policy.

## Requirements

### Requirement: refusal-is-one-type

When the access token authenticator refuses a value, the server SHALL return one refusal type that wraps the unauthenticated error, holds a reason from a fixed list and the token ID, and has one fixed text for every reason. This does not apply to the IP allowlist of a token: `ip-allowlist-token-lists` gives that refusal.

#### Scenario: same text for every reason
- **WHEN** the authenticator refuses an unknown, an expired, a revoked, a disabled and an inactive token in turn
- **THEN** the error text is the same in all cases and each error matches the unauthenticated error

#### Scenario: reason and token ID
- **WHEN** the authenticator refuses an expired token
- **THEN** the refusal holds the reason expired and the ID of that token

#### Scenario: unknown token has no ID
- **WHEN** the authenticator refuses a value of the form of a secret that no token has
- **THEN** the refusal holds the reason unknown token and an empty token ID

### Requirement: ended-token-answer-is-plain

When a request carries an expired, revoked or disabled access token, the server SHALL answer 401 with the same bytes and headers as for an unknown token, and SHALL NOT name the token.

#### Scenario: Pulumi route
- **WHEN** the Pulumi CLI sends an expired token and then an unknown token
- **THEN** both answers have the status 401, the same headers and the same body

#### Scenario: TFE-compatible route
- **WHEN** OpenTofu sends a token that the inactivity sweep disabled and then an unknown token
- **THEN** both answers have the status 401, the same headers and the same body

#### Scenario: tool-neutral route
- **WHEN** a client sends a revoked token and then an unknown token to a tool-neutral route
- **THEN** both answers have the status 401, the same headers and the same body

### Requirement: lookup-and-compare-before-status

When a request carries a value of the form of an access token secret, the server SHALL look the token up by the digest of the secret and compare the digest in constant time before it checks the status.

#### Scenario: a different stored digest
- **WHEN** the token store answers a record whose digest differs from the digest of the value
- **THEN** the server refuses the value as an unknown token

#### Scenario: ended and unknown share the path
- **WHEN** a client sends an expired token and a token that no record has
- **THEN** both requests reach the digest lookup and the digest compare before the refusal

### Requirement: audit-refusal-of-access-token

When the server refuses a value of the form of an access token secret on the request path, the server SHALL count the refusal and write an audit entry in the server scope with the outcome denied, the reason, the source address and the request ID, and the token ID when the token is known. The server SHALL write one entry for the first refusal of a key in a window of 1 minute, and a later entry SHALL give the number of the refusals that wrote no entry of their own. The key of a refusal that names a token is the token, the reason and the client. The key of any other refusal is the client and the reason. When the limits on the number of keys are reached, one entry SHALL give the number of the refusals over the limit, with the token ID when the limit is the one of the token. The server SHALL write the entry after the answer, so that the time of the answer does not depend on the write. This does not apply to a refusal by the IP allowlist of a token, which has its own entry, or to a request that the sign-in failure limit refuses with no lookup.

#### Scenario: ended token
- **WHEN** a client sends an expired token
- **THEN** one entry holds the reason expired and the ID of that token

#### Scenario: unknown token
- **WHEN** a client sends a value of the form of a secret that no token has
- **THEN** one entry holds the reason unknown token and no token ID

#### Scenario: repeated guesses
- **WHEN** one client sends 50 unknown values in one window, and one more in the next window
- **THEN** two entries exist, and the reason of the second entry says that 49 further refusals had no entry

#### Scenario: guesses do not hide a stored token
- **WHEN** a client sends more guesses than the limit records, and then a revoked token
- **THEN** one entry holds the reason revoked and the ID of that token

#### Scenario: token of a deleted principal
- **WHEN** a client sends a token whose principal was deleted
- **THEN** the entry holds the reason principal deleted and the ID of that token

#### Scenario: the store returns an unsafe ID
- **WHEN** the stored token ID does not have the form of a token ID: the prefix `tok-`, then ASCII letters, digits, `-`, `_` and `.`, in 64 bytes or fewer
- **THEN** the entry has an empty token ID and subject `token:unknown` and keeps the refusal reason

#### Scenario: the entry never holds the secret
- **WHEN** a client sends a token that the server refuses
- **THEN** no field of the entry holds the value, its digest or a part of it

#### Scenario: a value of another form
- **WHEN** a client sends a value that does not have the form of an access token secret
- **THEN** the access token decorator writes no entry

#### Scenario: a source over its limit
- **WHEN** the failure gate answers the rate-limit error
- **THEN** the decorator writes no entry and the answer stays the rate-limit answer

#### Scenario: the audit write fails
- **WHEN** the audit store cannot write the entry of a refusal
- **THEN** the client still gets the 401, the server logs the failure and counts it

### Requirement: own-list-status-filter

The own token list, `GET /api/dustpan/v1/me/tokens`, SHALL take the query name `status` with the value active, expiring or ended, and SHALL answer 400 for any other value.

#### Scenario: ended tokens of the caller
- **WHEN** a Developer sends `GET /api/dustpan/v1/me/tokens?status=ended` after one token expired, one was revoked and one was disabled
- **THEN** the page holds those three tokens of that person and no other token

#### Scenario: no status
- **WHEN** a Developer sends the request with no `status`
- **THEN** the page holds every token of that person

#### Scenario: another value
- **WHEN** a Developer sends `status=gone`
- **THEN** the server answers 400 with the code request.invalid-query and names active, expiring and ended

#### Scenario: other names stay refused
- **WHEN** a Developer sends `principal`, `limit` or `cursor`
- **THEN** the server answers 400

### Requirement: policy-shows-rotation-overlap

When a caller with the action server:read-tokens reads the token policy, the server SHALL answer the rotation overlap in seconds, read only.

#### Scenario: overlap shown
- **WHEN** an administrator sends `GET /api/server/token-policy`
- **THEN** the answer holds `rotationOverlapSeconds` with the value 86400

#### Scenario: overlap cannot be changed
- **WHEN** an administrator sends a `PATCH` that holds `rotationOverlapSeconds`
- **THEN** the server answers 400

### Requirement: rotation-overlap

When a holder rotates an access token without an end time, the server SHALL keep the old token valid until the overlap ends or the old expiry passes, whichever is first.

#### Scenario: old token inside overlap
- **WHEN** a client sends the old token before its end time
- **THEN** the server accepts the token

#### Scenario: old token after overlap
- **WHEN** a client sends the old token after its end time
- **THEN** the server answers 401
