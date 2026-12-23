## ADDED Requirements

### Requirement: join-with-token

The server SHALL accept a valid signed join only once per valid token for the pool.

#### Scenario: Plan then apply on a real runner
- **WHEN** a pinned real runner with a local launcher claims a plan job and an apply job
- **THEN** the plan ends succeeded, the apply ends succeeded, and the job links to the state write.

#### Scenario: Revoked or used join token
- **WHEN** a runner signs an otherwise valid join with a revoked or previously used token
- **THEN** the server returns 401 `token-used`, adds no runner and records no successful join.

#### Scenario: Unknown join token
- **WHEN** a runner signs an otherwise valid join with an unknown token
- **THEN** the server returns 404 `not-found`, adds no runner and records no successful join.

### Requirement: drain-retire

When the operator drains and retires a runner, the server SHALL stop new claims and end the runner without a hidden retry.

#### Scenario: Cancel then drain then retire
- **WHEN** the operator cancels a job and then drains and retires its runner
- **THEN** the canceled job stops, the drained runner takes no new claim, and the retired runner leaves the active list. The server keeps its record for audit.

#### Scenario: Drain race with in-flight claim
- **WHEN** drain arrives while a claim starts
- **THEN** the open claim finishes and the drained runner takes no new claim.

#### Scenario: Retire during a claim
- **WHEN** a principal with `namespace:manage-runners` retires a runner in that namespace during a claim without a prior drain
- **THEN** the server returns 204 and commits retirement, expiry of all its claims and one `runner-retired` change together
- **AND** the audit entry identifies the principal, namespace, pool and runner under `namespace:manage-runners`
- **AND** the takeover rules apply and all job sessions of that runner end
- **AND** a later signed heartbeat returns 403 `retired` and later requests on those sessions fail with `retired`.

#### Scenario: Cancel while runner is gone
- **WHEN** the operator cancels a running job whose runner stopped without a report
- **THEN** the job returns to queued and a second runner claims it once.

### Requirement: Claim expiry after a crash

When a runner that holds a claim stops without a report, the server SHALL expire the claim at lease end and offer the job again.

#### Scenario: Runner lost during a job
- **WHEN** a runner that holds a claim stops without a report
- **THEN** the claim expires at lease end and another runner takes the job, and the log shows the handoff.

### Requirement: Authorization actions on runner routes

When the e2e flow drives runner routes, the server SHALL check the read action on each list and the manage action on each drain and retire.

#### Scenario: List without grant
- **WHEN** a caller without the pool read grant lists pools
- **THEN** the server answers 403 with the runner forbidden code.

#### Scenario: Read and manage actions
- **WHEN** the e2e flow drives list, drain and retire with a least-privilege caller
- **THEN** the list needs the read action and drain and retire need the manage action, and a caller without each action gets 403.

### Requirement: Idempotency on drain and retire

When an operator repeats a drain or retire call with the same Idempotency-Key and body, the server SHALL check current authorization before it returns the stored answer.

#### Scenario: Replay with the same key
- **WHEN** an authorized operator repeats a drain or retire call with the same Idempotency-Key and body
- **THEN** the server returns the stored status and answer with `Idempotent-Replayed: true` and makes no second change.

#### Scenario: Operator lost the manage action
- **WHEN** the same operator repeats that request after losing `namespace:manage-runners`
- **THEN** the server returns 403 without the stored answer or a second change.

### Requirement: Matrix and cleanup

When the real-runner flow runs on any store, the suite SHALL run the same steps and remove the isolated test environment with its pool and runner after the run.

#### Scenario: Same flow on both stores over TLS
- **WHEN** the flow runs on SQLite and on PostgreSQL over TLS against the real binary
- **THEN** plan, apply, cancel, drain and retire pass on each store with no manual step.

#### Scenario: Teardown after failure
- **WHEN** the flow fails at any step
- **THEN** teardown removes the isolated pool and runner so the next run starts clean. If cleanup fails, the suite reports the leftover IDs and fails.
