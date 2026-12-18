# runner-pools Specification

## Purpose
The runner pools of a namespace can be listed from the CLI with one command. The command reads the pool list that the server returns, checks each pool of the answer before it prints, and writes no audit entry for a refusal that it makes before it sends a request.

## Requirements

### Requirement: List the runner pools from the CLI

When the caller runs `opendustpan runner pools list --namespace <ns>` with a token that holds namespace:read-runners, the CLI SHALL print one line for each pool of the namespace, sorted by name, and exit 0.

#### Scenario: List two pools
- **WHEN** the namespace holds the pools "jobs" and "sweeps" and the caller runs the command
- **THEN** the command prints two lines, "jobs" first, and exits 0

#### Scenario: Server refuses
- **WHEN** the server answers 403
- **THEN** the command prints the server message on stderr and exits 1

#### Scenario: Client-side refusal
- **WHEN** the caller omits `--namespace`, or the server answer has an unknown shape
- **THEN** the command prints a message on stderr that names the flag or the shape, prints no rows and exits 1
- **AND** the command writes no audit record, because the server audits what it refuses

### Requirement: Create join token

When a principal with namespace:manage-runners creates a join token, the server SHALL return the secret with prefix dpj_ once and keep only its SHA-256.

#### Scenario: Create token for pool
- **WHEN** principal with namespace:manage-runners creates a join token for one pool
- **THEN** server returns the secret once with prefix dpj_ and keeps only its SHA-256 with 1 hour expiry by default and 7 day maximum

### Requirement: One-use join

When a second join arrives with one used join token, the server SHALL refuse it with error token-used.

#### Scenario: Second join refused
- **WHEN** a second join arrives with one used join token
- **THEN** server answers token-used and stores no second runner

#### Scenario: Expired token refused
- **WHEN** a join arrives with an expired join token
- **THEN** server answers token-expired and stores no runner

#### Scenario: Revoked token refused
- **WHEN** a join arrives with a revoked join token
- **THEN** server answers token-used and stores no runner

#### Scenario: Pool mismatch refused
- **WHEN** a join arrives with a token of another pool
- **THEN** server answers invalid and stores no runner

#### Scenario: Bad challenge refused
- **WHEN** a join carries a bad JoinChallenge signature
- **THEN** server answers bad-proof and stores no runner

### Requirement: Revoke and list tokens

When a principal with namespace:manage-runners revokes an unused join token, the server SHALL mark the token revoked and refuse a later join with that token.

#### Scenario: Revoke unused token
- **WHEN** principal with namespace:manage-runners revokes an unused token
- **THEN** later join with that token is refused

### Requirement: Refuse TFE agent token

When a request creates a TFE agent token on POST /api/v2/agent-pools/{id}/authentication-tokens, the server SHALL resolve the pool ID to its namespace, answer not-found for an unknown pool, answer forbidden without the namespace:manage-runners grant on that namespace, and otherwise refuse the request with a JSON:API error that names POST /pools/{pool}/join-tokens. No answer stores a token.

#### Scenario: Unknown pool ID
- **WHEN** a request creates a TFE agent token for a pool ID that does not exist
- **THEN** server answers 404 with the JSON:API not-found error

#### Scenario: No manage-runners grant
- **WHEN** a caller without the namespace:manage-runners grant on the namespace of the pool creates a TFE agent token
- **THEN** server answers 403

#### Scenario: TFE token create refused
- **WHEN** a caller with the namespace:manage-runners grant on the namespace of the pool creates a TFE agent token
- **THEN** server answers a JSON:API error that names POST /pools/{pool}/join-tokens
- **AND** server writes the refusal to the audit log and stores no token

### Requirement: Claim both tools

When Pulumi jobs and OpenTofu jobs wait in one pool, the server SHALL assign each job through poll to a runner of that pool.

#### Scenario: Pulumi and OpenTofu jobs claimed
- **WHEN** Pulumi and OpenTofu jobs wait in one pool
- **THEN** server assigns each job to the polling runner of the pool

#### Scenario: Concurrent polls
- **WHEN** two runners poll at once for one queued job
- **THEN** server assigns the job to one runner and the other poll gets no work

### Requirement: Unmatched labels stay queued

When a job asks for labels that no runner has, the server SHALL keep the job in state queued.

#### Scenario: No runner matches
- **WHEN** a job asks for labels that no runner has
- **THEN** job stays queued and the job read lists each requested label that no runner reports

### Requirement: Start a job with required labels

The REST start of a job SHALL take an optional field `requiredLabels`, an object of label keys and values. The server SHALL set no default label. The server SHALL refuse a start with more than 32 labels, a key or a value that breaks the label syntax, or a key or a value longer than 63 bytes, with 400 and the code `job.invalid`, and the error SHALL NOT repeat the value. The idempotency compare SHALL include the required labels, and the audit entry of the start SHALL list them.

#### Scenario: Start with required labels
- **WHEN** a caller starts a job with `requiredLabels` `{"gpu":"a100"}`
- **THEN** the job document lists `requiredLabels` `{"gpu":"a100"}` and the audit entry of the start has the change `required-labels` with the value `gpu=a100`

#### Scenario: Label set not valid
- **WHEN** a caller starts a job with 33 labels, or with the key `GPU!`
- **THEN** the start fails with 400 and the code `job.invalid`, and the server stores no job

#### Scenario: Same key with other labels
- **WHEN** a caller retries a start with the same `Idempotency-Key` and other required labels
- **THEN** the start fails with 422 and the code `request.idempotency-key-reused`

### Requirement: Lease expiry and takeover

When the claim lease of a dead runner expires, the server SHALL return the claim to the queue for takeover by another runner.

#### Scenario: Runner killed
- **WHEN** a runner dies during a job and its 60 second lease expires
- **THEN** another runner claims the same job and audit records the takeover

#### Scenario: Stale owner renew refused
- **WHEN** the first owner returns after takeover and renews the lost claim
- **THEN** server refuses the renew and keeps the lease with the takeover owner

#### Scenario: Retired live claim expires
- **WHEN** a runner is retired while its claim is still live
- **THEN** claim returns to the queue and no renew revives it

### Requirement: Must rejoin after long offline

When a runner with an expired key polls, the server SHALL answer must-rejoin and assign no work.

#### Scenario: Expired key polls
- **WHEN** a runner offline more than 30 days polls with an expired key
- **THEN** server answers must-rejoin and assigns no work

### Requirement: Retired runner refused

When a retired runner polls or renews a claim, the server SHALL refuse the request with error retired.

#### Scenario: Retired runner polls
- **WHEN** a retired runner polls or renews a claim
- **THEN** server refuses the poll and the renew with error retired

#### Scenario: Retired session request refused
- **WHEN** a job session of a retired runner sends a later request
- **THEN** server refuses the session request with error retired

### Requirement: Proof replay refused

When a runner poll repeats a proof nonce or carries a stale time, the server SHALL answer bad-proof and assign no work.

#### Scenario: Replayed proof
- **WHEN** a poll repeats a proof nonce or carries a stale time
- **THEN** server answers bad-proof and assigns no work

### Requirement: Base long poll wait

When a runner polls with no waiting work, the server SHALL try Claim at once, then hold the poll up to 50 seconds and recheck at least every 5 seconds.

#### Scenario: Work arrives during wait
- **WHEN** a job starts while a runner poll waits
- **THEN** waiting poll returns the new work without a second poll

#### Scenario: No work in wait window
- **WHEN** no job starts within the 50 second wait
- **THEN** poll ends with no work and the runner polls again

### Requirement: Renew owner check

When a runner renews a claim owned by another runner, the server SHALL refuse the renew.

#### Scenario: Renew by other runner
- **WHEN** a runner renews a claim owned by another runner
- **THEN** server refuses the renew and keeps the lease with its owner

### Requirement: Heartbeat and rotation

When a runner sends a heartbeat, the server SHALL answer cancelled claims, dead claims, drain state and rotateKey state.

#### Scenario: Heartbeat lists state
- **WHEN** a runner sends a heartbeat every 15 seconds
- **THEN** answer lists cancelled claims, dead claims, drain flag and rotateKey for a key older than 25 days

#### Scenario: Session open renew
- **WHEN** the runner renews after the launcher opens its session
- **THEN** runner renew answers sessionOpen true and stops renewing

#### Scenario: Cancel renew
- **WHEN** a runner renews during a cancel
- **THEN** renew answers canceled true

### Requirement: Request limits

When a runner request misses Dustpan-Release or exceeds 4 MiB, the server SHALL refuse it with error invalid.

#### Scenario: Release mismatch refused
- **WHEN** a runner request misses or mismatches Dustpan-Release
- **THEN** server answers invalid with no state change

#### Scenario: Oversize body refused
- **WHEN** a runner JSON body exceeds 4 MiB
- **THEN** server answers invalid with no state change

#### Scenario: Wrong pool key refused
- **WHEN** a runner uses a key of another pool
- **THEN** server answers bad-proof with no claim

### Requirement: Live log read stream

When a principal with unit:read-logs reads the log of a running job, the server SHALL stream stored chunks in chunk order while the job runs.

#### Scenario: Read while running
- **WHEN** a principal with unit:read-logs reads the log of a running job
- **THEN** log read route with action unit:read-logs streams stored chunks in order as JSON lines

#### Scenario: Resume after disconnect
- **WHEN** a log reader disconnects and reads again with its last chunk number
- **THEN** server resumes from the next unseen chunk in order

### Requirement: A 4xx answer of an inventory command names one step

An inventory command of the CLI SHALL add one step to the text of a 401, 403 or 404 answer: set the admin token, ask for a grant, or check the namespace and the name.

#### Scenario: Access denied
- **WHEN** `opendustpan runner pools list` gets a 403 answer
- **THEN** the error holds the server message, the step to ask a site administrator for a grant and the command to run again
