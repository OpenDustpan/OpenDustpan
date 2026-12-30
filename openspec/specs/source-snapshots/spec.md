# source-snapshots Specification

## Purpose
The server pins a job to a Git commit at start and keeps its source snapshot available to the runner even if the branch moves.

## Requirements

### Requirement: One live snapshot for each commit of a repository

The server SHALL keep one live source snapshot for each combination of namespace, Git host connection, repository, commit and source filter. Jobs on one combination SHALL share it. A failed snapshot SHALL not be live. A snapshot whose fetch ended with no result SHALL count as failed.

#### Scenario: Two jobs on one commit
- **WHEN** two jobs of one namespace start on the same commit
- **THEN** both name one snapshot, and the server gets the pack one time

#### Scenario: A start after a failed fetch
- **WHEN** the fetch of a commit failed and a new job starts on it
- **THEN** the job gets a new snapshot and a new fetch

#### Scenario: A fetch that ends with no result
- **WHEN** the server stopped during each attempt of a fetch, and no attempt is left
- **THEN** the jobs of the snapshot fail with a reason, and the next job on the commit gets a new snapshot and a new fetch

#### Scenario: Another namespace
- **WHEN** a job of another namespace starts on the same commit
- **THEN** it gets a snapshot of its own

### Requirement: The server gets the pack before the runner needs it

The transaction of the start of a runner job SHALL store the full commit ID on the job and start the fetch. The server SHALL write the pack encrypted, bound to its snapshot, and SHALL record its size and SHA-256.

#### Scenario: A ref that does not exist
- **WHEN** a developer starts a job on a ref that the repository does not have
- **THEN** the answer is 422 `job.ref-not-found`, it names the ref and the repository, no job exists, and one denied audit entry has the refusal and no text of the request

#### Scenario: A Git host that does not answer
- **WHEN** a developer starts a job and the Git host does not give the commit
- **THEN** the answer is 503 `job.source-unavailable` with `Retry-After`, no job exists, and one denied audit entry has the refusal

#### Scenario: A ref that is not a branch or a tag
- **WHEN** a developer starts a job on the ref `pull/7/head`
- **THEN** the answer is 422 `job.ref-not-found`, also when the Git host has a commit for it

#### Scenario: Too many starts with no job
- **WHEN** 10 starts of one caller in one minute asked the Git host and made no job, and the caller starts another one
- **THEN** the answer is 429 `job.source-limit` with `Retry-After`, the server does not ask the Git host, one denied audit entry has the limit and the later refusals are counted, and a start of another caller in another namespace makes its job

#### Scenario: One limit for each way to start
- **WHEN** 10 starts of one caller through the jobs API asked the Git host and made no job, and the caller fires a trigger
- **THEN** the answer is 429 `job.source-limit`, also for the other order and for the 30 starts of a namespace

#### Scenario: Retries at the same time
- **WHEN** some starts with one `Idempotency-Key` ask the Git host at the same time
- **THEN** they give one job, and each start but the one that made the job counts as a start with no job

#### Scenario: A retry after the branch moved
- **WHEN** a client sends a start again with the same `Idempotency-Key` after a push to the branch
- **THEN** the answer is the first job with its commit, and no second fetch exists

#### Scenario: A retry after a lost permission
- **WHEN** a client sends a start again with the same `Idempotency-Key`, and the caller does not hold each permission of the first job
- **THEN** the answer is a refusal with no job, and an automatic start of a trigger that is off gets no job either

#### Scenario: A failure in an automatic start
- **WHEN** the store, the planner, the policy or the Git host fails during an automatic start
- **THEN** the caller gets the class of the refusal, or an outage, with a fixed text, and only the log has the text of the failure

#### Scenario: A permission that goes away during the start
- **WHEN** a caller loses the permission for the start while the Git host answers
- **THEN** the start makes no job, for a direct start, a fired trigger, a drift check and an agent

#### Scenario: A commit in the request
- **WHEN** a request names a commit and a protected branch
- **THEN** the job has that commit with the source `request`, `refProtected` is false, and a commit that the Git host does not find gives 422 `job.ref-not-found`

#### Scenario: A commit that the server chose
- **WHEN** the planner of the server sets the commit of a job, and the branch has another head
- **THEN** the job keeps the commit of the planner with the source `server`

#### Scenario: A commit that the server cannot get
- **WHEN** a request for a runner job names a commit and no connection
- **THEN** the answer is 422 `job.unsupported`, and no job exists

#### Scenario: A push after the start
- **WHEN** a developer starts a plan on a branch, and a push moves the branch before a runner claims the job
- **THEN** the plan reads the code of the commit of the start, in the directory of the code location

#### Scenario: A start that rolls back
- **WHEN** the start of a job fails in its transaction
- **THEN** no snapshot and no fetch exists

#### Scenario: A filter that this release cannot serve
- **WHEN** the source filter of the namespace allows submodules
- **THEN** the fetch fails with the reason "this server release cannot get submodules or Git LFS objects"

### Requirement: A launcher reads only the code of its own claim

The server SHALL give a snapshot only to the job session whose claim names the job of the snapshot. It SHALL answer `source-not-ready` with `Retry-After` while the fetch runs, and `source-failed` with the reason after a failure.

#### Scenario: The fetch still runs
- **WHEN** a launcher asks for the source before the fetch ends
- **THEN** the answer is 409 `source-not-ready` with `Retry-After`

#### Scenario: The fetch failed
- **WHEN** the Git host does not have the commit
- **THEN** the phase ends as failed, the reason names the commit, and no step starts

#### Scenario: A lost claim
- **WHEN** another runner took over the claim
- **THEN** the first session gets `claim-lost` and no byte of the pack

### Requirement: A job with a commit never runs without its code

The server SHALL answer `source-failed` for a job that names a commit and has no snapshot. No step of the job SHALL start.

#### Scenario: A restore while a job waits
- **WHEN** an operator restores a backup that has a job in the queue
- **THEN** the phase of the job fails with the reason "the source of this job is not on the server; start the job again"

### Requirement: Old snapshots are deleted

The server SHALL delete a snapshot and its blobs 7 days after the end of the last job that names it, with an audit entry. It SHALL not delete a snapshot of a job that is not at its end. It SHALL delete no blob while a backup or a restore runs. It SHALL also delete a blob of an existing namespace that belongs to no snapshot and that is older than 7 days.

#### Scenario: A job that waits for a long time
- **WHEN** a job waits 10 days for an approval
- **THEN** its snapshot still exists for the apply

#### Scenario: A job starts while the server deletes old snapshots
- **WHEN** a job starts on the commit of a snapshot whose last job ended more than 7 days ago
- **THEN** the job gets that snapshot or a new one, and the server does not delete it

#### Scenario: The server stops during the delete
- **WHEN** the server stops after the delete of the blobs and before the delete of the record
- **THEN** no job uses the snapshot, and the next sweep deletes the record
