## ADDED Requirements

### Requirement: Local execution stays local

When the Developer runs tofu plan on a workspace with `execution-mode` `local`, the server SHALL leave the run to local execution.

#### Scenario: Local workspace runs locally
- **WHEN** the Developer runs tofu plan on a workspace with execution-mode local
- **THEN** the CLI runs the plan locally and never reaches a runner.

### Requirement: Run grant refused

When a principal without the run grant on the workspace starts a remote plan, the server SHALL refuse the run.

#### Scenario: Missing grant refused
- **WHEN** a principal without the run grant on the workspace starts a remote plan
- **THEN** the server answers a JSON:API error that names the run grant and starts no job.

### Requirement: Configuration upload is a file set

When the CLI uploads a configuration version to an agent workspace, the server SHALL hold it as a file set through one signed upload URL with a short expiry.

#### Scenario: Bad archive refused
- **WHEN** the CLI uploads an archive that fails the checks
- **THEN** the server refuses the version with a JSON:API error and never changes the archive.

#### Scenario: Upload URL takes one content
- **WHEN** the CLI sends other bytes through the signed URL after an upload
- **THEN** the server refuses them, and the first content stays.

#### Scenario: Same upload again
- **WHEN** the CLI sends the same bytes again before the expiry
- **THEN** the server answers 200 and changes nothing.

#### Scenario: Unchanged configuration after the retention period
- **WHEN** the file set of an old upload is redacted and the CLI uploads the same configuration
- **THEN** the server stores a new file set and the plan runs.

#### Scenario: Redaction of a file set with copies
- **WHEN** a person redacts a file set and two more uploads of the workspace have the same content
- **THEN** the answer names the two uploads, and one option redacts all of them.

#### Scenario: Storage of a workspace is full
- **WHEN** an upload would pass the limit of the stored bytes of the workspace
- **THEN** the server redacts the oldest uploads whose runs ended with no apply phase, until the upload fits, with one audit entry each, and stores the upload.

#### Scenario: Storage of a workspace is full of uploads in use
- **WHEN** an upload would pass the limit, and the uploads whose runs ended with no apply phase do not make enough room
- **THEN** the server redacts nothing and answers 422 with the limit, the size in use and the way to make room, and stores nothing.

#### Scenario: Upload that no run uses
- **WHEN** no run uses an upload for 24 hours
- **THEN** the server redacts it and writes an audit entry with the cause.

### Requirement: Speculative plan on runner

When the Developer runs tofu plan on a workspace with `execution-mode` `agent`, the server SHALL start a plan job on a runner with only the fixed arguments from the allowlist.

#### Scenario: Plan streams runner log
- **WHEN** the Developer runs tofu plan on a workspace with execution-mode agent
- **THEN** the CLI streams the log of the plan phase to completion.

#### Scenario: Unknown argument refused
- **WHEN** the CLI sends a plan argument outside the allowlist
- **THEN** the server refuses the run with a JSON:API error.

### Requirement: Pool required

When the workspace sets `execution-mode` `agent` but the namespace has no runner pool with the purpose `jobs`, the server SHALL refuse the run with 409 and the error code `runner.pool-required` and SHALL start no job.

#### Scenario: Missing pool refused
- **WHEN** the namespace has no runner pool for jobs
- **THEN** the server refuses the run with 409 and a JSON:API error with the code `runner.pool-required` and the meta args `purpose` with the value `jobs` and `feature` with the value `remote-plans`, and starts no job.

### Requirement: Keep the last pool of an agent workspace

While a workspace of a namespace has `execution-mode` `agent`, the server SHALL refuse each change that takes the last runner pool for jobs from that namespace, with 409 and the error code `runner.pool-needed`. The answer SHALL give the number of these workspaces and say to set them to `local` first. The server SHALL refuse `execution-mode` `agent` with 409 `runner.pool-required` while the namespace has no runner pool for jobs.

#### Scenario: Last pool kept
- **WHEN** a person deletes the last runner pool for jobs of a namespace with two `agent` workspaces
- **THEN** the server answers 409 `runner.pool-needed` with the number 2, and the pool stays.

#### Scenario: Named pool kept
- **WHEN** a person deletes a runner pool that an `agent` workspace names in its settings, and the namespace has another pool for jobs
- **THEN** the server answers 409 `runner.pool-in-use`, and the pool stays.

#### Scenario: Pool removed after the workspaces are local
- **WHEN** each workspace of the namespace is `local` and a person deletes the last pool
- **THEN** the server deletes the pool.

#### Scenario: Both changes at the same time
- **WHEN** one request deletes the last pool and another sets a workspace to `agent` at the same time
- **THEN** the server refuses one of the two.

#### Scenario: Agent mode with no pool
- **WHEN** a person sets `execution-mode` `agent` in a namespace with no runner pool for jobs
- **THEN** the server answers 409 `runner.pool-required` and the workspace stays `local`.

### Requirement: Set the pool of a workspace

When a person with `unit:manage` writes `agent-pool-id` of a workspace, the server SHALL set the runner pool in the settings of the workspace. A read SHALL answer the ID of the effective pool: the pool that the workspace names, or the default of the namespace. The server SHALL refuse a pool that the workspace cannot use with 422 and the error code `unit-settings.pool-unknown`, with one answer for each cause.

#### Scenario: Pool set
- **WHEN** a person with `unit:manage` writes the ID of a pool for jobs of the namespace
- **THEN** the settings of the workspace name that pool, a read answers its ID, and the audit log has one entry.

#### Scenario: Pool of another namespace
- **WHEN** a person writes the ID of a pool of another namespace, and then an ID that no pool has
- **THEN** both answers are 422 `unit-settings.pool-unknown` with the same text, and the settings do not change.

#### Scenario: No permission to manage
- **WHEN** a principal with no `unit:manage` writes `agent-pool-id`
- **THEN** the server refuses the write, the settings do not change, and the audit log has an entry of the denial.

### Requirement: Write the mode and the pool together

When a `PATCH` of a workspace writes `execution-mode` or `agent-pool-id`, the server SHALL apply all of the request or none of it. The server SHALL refuse a setting that it does not have with 422 and the name of the field. When a create asks for a mode other than `local` or names a pool, the server SHALL answer 422 and make no workspace.

#### Scenario: One field refused
- **WHEN** a person with `unit:manage` writes `execution-mode` `agent`, the ID of a pool for jobs and a setting that the server does not have
- **THEN** the server answers 422 with the name of that setting, and the mode and the pool do not change.

#### Scenario: Setting with its present value
- **WHEN** a person writes `execution-mode` `agent` with a pool, and `auto-apply` with the value that a read answers
- **THEN** the server sets the mode and the pool, and the audit log has one entry.

#### Scenario: Back to local
- **WHEN** a person writes `execution-mode` `local` with an empty `agent-pool-id`
- **THEN** the workspace is `local`, and the settings of the workspace keep their pool for its other jobs.

#### Scenario: Create that asks for agent
- **WHEN** a person makes a workspace with `execution-mode` `agent`
- **THEN** the server answers 422 and makes no workspace.

### Requirement: Gate refusal ends errored

When the gates of change propose refuse the remote plan, the server SHALL end the run as errored and name the decision record in the log.

#### Scenario: Gate refusal names record
- **WHEN** the gates of change propose refuse the remote plan
- **THEN** the run ends as errored, and the CLI shows a log that names the gate or the decision record.

### Requirement: Refuse non-speculative run

When the CLI sends a configuration version with `speculative` false, the server SHALL refuse it with a JSON:API error that names local execution.

#### Scenario: Non-speculative refused
- **WHEN** the CLI sends speculative false
- **THEN** the server refuses the version and names local execution.

### Requirement: Refuse apply routes

When the CLI calls an apply route on a speculative-only workspace, the server SHALL answer the speculative-only error.

#### Scenario: Apply refused
- **WHEN** the CLI calls actions/apply or actions/discard
- **THEN** the server answers the speculative-only error.

### Requirement: Cancel of a plan

When the CLI cancels a speculative plan run, the server SHALL cancel its plan job.

#### Scenario: Cancel stops the job
- **WHEN** the CLI cancels a speculative plan run
- **THEN** the server cancels the plan job.

### Requirement: Variables stay secret

When the CLI sends a run variable, the server SHALL seal it for the run only, give it only to the runner of the claim, and delete it when the job ends.

#### Scenario: Too many values to mask
- **WHEN** the variables hold more values than the masker takes
- **THEN** the server answers 422 with the limit and the count, and starts no job.

#### Scenario: Job at its end
- **WHEN** the job ends in any state
- **THEN** the server holds no value of its variables.

#### Scenario: Secret variable masked
- **WHEN** the CLI sends a run variable
- **THEN** the job log, the audit entry and the API answer hold only the mask.

#### Scenario: Split value masked
- **WHEN** a secret value splits across two log chunks
- **THEN** the streamed log holds only the mask.

### Requirement: Signed log read

When the CLI reads the log through the signed URL, the server SHALL allow only the bound job, phase and principal within its expiry after it checks the log read grant at mint and at read.

#### Scenario: Expired URL refused
- **WHEN** the CLI reads the log URL after its expiry
- **THEN** the read fails closed.

#### Scenario: Replayed URL refused
- **WHEN** a caller replays the URL for another job or principal
- **THEN** the read fails closed.

#### Scenario: Missing grant refused
- **WHEN** the principal holds no log read grant on the unit
- **THEN** the mint and the read fail closed.

### Requirement: Poll answers without 404

When the CLI polls during a remote plan, the server SHALL answer the poll routes without 404.

#### Scenario: Poll routes answer
- **WHEN** the CLI polls run-events, task stages, the runs of the workspace, queue or capacity during a remote plan
- **THEN** each route answers without 404.
