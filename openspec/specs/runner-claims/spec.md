# runner-claims Specification

## Purpose
This capability covers the runner loop of the runner protocol. The loop polls for work, renews its claim after a third of the lease, sends heartbeats, and stops the work when the server answers claim-lost, retired or bad-proof. It also covers which runner of a pool gets a phase after a refusal. It does not cover the runner command or the other rules for how the server picks work.

## Requirements

### Requirement: Poll loop

While a runner runs, the runner loop SHALL poll the existing route `POST /runner/v1/poll` with the runner key, and poll again after a 204 answer.

#### Scenario: Work waits
- **WHEN** The loop polls and work of its pool waits.
- **THEN** The answer holds one assignment and the loop starts the work.

#### Scenario: No work
- **WHEN** The loop polls and no work waits.
- **THEN** The server answers 204 after the wait and the loop polls again.

#### Scenario: Another pool
- **WHEN** A runner of another pool polls while work waits in this pool.
- **THEN** The server answers 204 and the work stays queued.

#### Scenario: Retired runner
- **WHEN** A retired runner polls.
- **THEN** The server answers 403 with `retired`, the loop stops and no work starts.

#### Scenario: Bad proof
- **WHEN** A poll carries a bad or replayed proof.
- **THEN** The server answers 401 with `bad-proof` and the loop stops.

#### Scenario: Rate limit
- **WHEN** The server answers 429 with `rate-limited`.
- **THEN** The loop waits for `Retry-After` and polls again.

### Requirement: Renew the claim by the pool lease

While the loop holds a claim, it SHALL renew the claim through the existing route `POST /runner/v1/claims/{operation}/renew` after a third of the lease of the pool, and SHALL send the existing heartbeat every 15 s.

#### Scenario: Holder renews
- **WHEN** The loop renews before expiry.
- **THEN** The server moves the expiry to now plus the lease of the pool.

#### Scenario: Lease of the pool
- **WHEN** A pool sets no lease.
- **THEN** The lease is 90 s, and the pool shows that effective value in the API.

#### Scenario: Lost claim
- **WHEN** The renew answer is 409 with `claim-lost`.
- **THEN** The loop stops the work at once and reports nothing more.

### Requirement: Fence claim writes

When a claim write carries a stale fence, the server SHALL deny the write and keep the stored claim state.

#### Scenario: Fence moved
- **WHEN** A claim write carries a stale fence.
- **THEN** The server denies the write and keeps the stored claim state.

### Requirement: Record the reason of a claim release

A claim release with a reason that is not one of the refusal reasons
`step-user-refused`, `launcher-exit`, `operation-pod-refused`,
`image-pull-failed`, `sandbox-start-failed` and `work-refused` SHALL release the claim as a give-back and then write the audit
entry `claim-released` with the action `runner:claim`, the outcome `success`,
the runner as subject, and the changes `event`, `operation` and `reason`. The
reason SHALL be at most 256 bytes of UTF-8 text with only printable characters.
The server SHALL refuse another reason with 400 `invalid` before any release,
SHALL write a denied audit entry that holds no byte of the reason, and SHALL
keep the claim. The record and the log line SHALL hold no CR, LF or other
character that is not printable, also when no check refused the reason.

#### Scenario: A release with a plain reason
- **WHEN** a runner releases its claim with the reason `canceled`
- **THEN** the answer is 204, the claim is released, and the audit log holds one entry `claim-released` with the operation and the reason `canceled`

#### Scenario: A release with a LF in the reason
- **WHEN** a runner releases its claim with a reason that holds a LF
- **THEN** the answer is 400 `invalid`, the claim stays, no entry `claim-released` is written, and one denied entry `runner.claim.release.refused` holds no byte of the reason

#### Scenario: A release with a reason over the limit
- **WHEN** a runner releases its claim with a reason of 257 bytes
- **THEN** the answer is 400 `invalid` and the claim stays

#### Scenario: A record with no check before it
- **WHEN** the record of a release gets a reason with CR, LF and a control character
- **THEN** the entry holds the reason without those characters

### Requirement: Another runner gets a refused phase first

When a runner releases a phase with a refusal reason and another runner of the pool can take the phase, the server SHALL NOT give the phase to a runner that refused it for 2 minutes. Another runner can take the phase when it is online, is not draining, is not retired and holds each label that the job requires. When no other runner can take the phase, the server SHALL offer it to every runner of the pool at once.

#### Scenario: Another runner is online
- **WHEN** runner A releases a phase with `image-pull-failed` while runner B of the same pool is online, and both poll
- **THEN** runner B gets the phase, and runner A does not get it in the next 2 minutes

#### Scenario: Two runners refused
- **WHEN** runner A and then runner B refuse a phase while runner C of the same pool is online
- **THEN** neither A nor B gets the phase in the next 2 minutes, and C can take it

#### Scenario: No other runner
- **WHEN** runner A refuses a phase, and each other runner of the pool is offline, is draining or does not hold a required label
- **THEN** runner A can take the phase again at once

#### Scenario: The other runner gives the phase back
- **WHEN** runner A refuses a phase, and runner B takes it and gives it back with no refusal reason in the 2 minutes
- **THEN** runner A does not get the phase before the end of the 2 minutes

#### Scenario: The other runners stay busy
- **WHEN** runner A refuses a phase and no other runner takes it in 2 minutes
- **THEN** runner A can take the phase again

### Requirement: Record each refusal of a phase

The server SHALL store each refusal of a phase with the ID of the runner, the refusal reason and the time, in the transaction of the release. When the phase goes to another runner first, the refusal SHALL also have the end of that time. A later refusal SHALL end the time of the earlier refusals. The job API SHALL show the refusals of each phase, the oldest first. The number of refusals that fails a phase SHALL be the length of this list. When the plan phase runs again for a new plan, the server SHALL empty this list.

#### Scenario: The plan phase runs again
- **WHEN** a plan phase with two refusals succeeded, and its plan is stale at the dispatch of the apply phase
- **THEN** the next run of the plan phase starts with no refusal

#### Scenario: A person looks for the faulty host
- **WHEN** a phase failed after three refusals, and a person reads the job
- **THEN** each refusal names its runner, its reason and its time

#### Scenario: A person without namespace:read-runners reads the job
- **WHEN** a person with `job:read` and without `namespace:read-runners` reads a job with a refusal
- **THEN** the refusal has the ID of the runner, a reason of the fixed list and the times, and no name, host, label or pool of the runner

#### Scenario: A give-back is no refusal
- **WHEN** a runner releases a phase with a reason that is not a refusal reason
- **THEN** the list of refusals does not change, and the runner that gave the phase back can take it again at once
