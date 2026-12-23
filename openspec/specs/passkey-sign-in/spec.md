# passkey-sign-in Specification

## Purpose
A person signs in to the console with a passkey, with no user name and no password. This capability covers the limits of its two public routes: what a caller who has not signed in can spend, and what that caller can never take from another person of the same source address. A break-glass account keeps its way in during a flood of bad requests. It stops at a flood of all of the network or all of the CPU time, which needs a limit in front of the server.

## Requirements

### Requirement: Bad requests of others do not refuse a sign-in

When a finish of a passkey sign-in has a valid, unused challenge, the server SHALL check its response, also when the failure budget of the source address is spent. When a finish has no valid, unused challenge, the server SHALL refuse it with no signature check, and SHALL spend one unit of the failure budget. When that budget is spent, the refusal SHALL be 429 with the error code `auth.rate-limited`.

#### Scenario: Break-glass sign-in after a flood of bad ends
- **WHEN** one address sent 1,000 bad ends and a break-glass account signs in from the same address
- **THEN** the server starts the session

#### Scenario: End with no challenge over the budget
- **WHEN** an address with a spent failure budget sends an end with no valid challenge
- **THEN** the server answers 429 and checks no signature

### Requirement: One try for each challenge

A server process SHALL check at most one response for a challenge that it remembers. It SHALL remember the last 10,000 used challenges until they expire. A failed end SHALL write no record of the challenge in the database. A response that passed SHALL give no second session on any server process.

#### Scenario: Second end with the same challenge
- **WHEN** a client sends a bad response and then a good response for the same challenge
- **THEN** the server answers 401 to the second and checks no signature

#### Scenario: Replay on another server process
- **WHEN** a client sends a response that passed to a new server process on the same database
- **THEN** the server answers 401 and starts no session

### Requirement: Places for the checks

The server SHALL check responses in a fixed number of common places, one for each two CPU cores and one at least. The passkeys of break-glass accounts SHALL have one place of their own. The source addresses SHALL take turns. When no place is free for 5 seconds, the server SHALL answer 503 with the error code `mfa.sign-in-busy` and the header `Retry-After`, and the challenge SHALL stay good for the same response.

#### Scenario: Full common places
- **WHEN** each common place is taken and a break-glass account ends its sign-in
- **THEN** the server checks its response with no wait for a common place

#### Scenario: No free place
- **WHEN** no place is free for an end before its wait ends
- **THEN** the server answers 503 with `Retry-After`, and the same response passes later

### Requirement: A known break-glass passkey does not wait behind a flood

Each server process SHALL know the credential IDs of the break-glass accounts, and SHALL load them at the start and each 60 seconds. An end that names a known one SHALL have a queue of its own with one place for each passkey, and SHALL NOT count for the limits of the waiting ends. The store SHALL decide the account and the result. After a failed load the process SHALL keep the last set and log the error.

#### Scenario: Break-glass sign-in during a flood on a slow database
- **WHEN** 1,200 clients of one address send ends without a pause, the database is slow, and a break-glass account ends its sign-in from the same address
- **THEN** the sign-in passes in less than 5 seconds

#### Scenario: Many ends with one known credential ID
- **WHEN** a caller sends many ends with the credential ID of one break-glass account
- **THEN** another break-glass account ends its sign-in in less than 5 seconds, also on a slow database

#### Scenario: Count of the failures of a break-glass account
- **WHEN** many ends with a wrong signature for a break-glass passkey arrive at the same time
- **THEN** no request writes a count, and one worker writes the count after at most a few seconds

#### Scenario: Wrong signature for a known passkey
- **WHEN** a client ends a sign-in with a wrong signature for a break-glass passkey that the process knows, and for one that it does not know yet
- **THEN** both answers are the same

### Requirement: Waiting ends have a limit

The server SHALL hold at most 1,000 waiting ends of one source address and 4,000 of all addresses. It SHALL answer one more at once with 503, the error code `mfa.sign-in-busy` and the header `Retry-After`. It SHALL refuse a body of an end above 16 KiB before the end waits.

#### Scenario: One end more than the limit
- **WHEN** 1,000 ends of one address wait and the address sends one more
- **THEN** the server answers 503 with no wait, and an end of another address gets its turn

#### Scenario: Large body
- **WHEN** a client sends an end with a body above 16 KiB
- **THEN** the server answers 413 and the end does not wait

### Requirement: An unknown passkey looks like a wrong signature

When a response names a passkey that does not exist, the server SHALL run one signature check against a key that no person has, and SHALL give the same answer as for a wrong signature. The server SHALL never give the credential ID of a break-glass account to a caller who has not signed in.

#### Scenario: Unknown credential
- **WHEN** a client ends a sign-in with a credential that the server does not know
- **THEN** the server runs one signature check and answers 401 `mfa.sign-in-failed`

#### Scenario: Public answers name no credential
- **WHEN** a caller who has not signed in calls each public route of a server with a break-glass account
- **THEN** no answer holds the credential ID of that account

### Requirement: A start is slowed and not refused

After 30 starts of one source address, with one more each 2 seconds, the server SHALL wait 1 second before it answers a start of that address. It SHALL refuse no start for the count of starts or of failed ends. The slowed starts of one address SHALL write at most one audit entry in a minute.

#### Scenario: Many starts of one address
- **WHEN** one address sends 1,000 starts and then a person starts a sign-in from the same address
- **THEN** each start gets its options, and the person signs in
