## ADDED Requirements

### Requirement: Report a result after the loss of the claim
When the launcher lost its claim after a step that changes resources began, it SHALL send the
finish of the phase with `leaseLost`, and no other call of the session. It SHALL first end each
step. A phase in which no such step began SHALL send nothing.

#### Scenario: Killed apply
- **WHEN** the server does not answer until the lease ends while an apply runs
- **THEN** the launcher kills the step and sends `succeeded: false` with the reason `step apply: the claim is lost`

#### Scenario: Killed step that may fail
- **WHEN** the launcher kills a step with `allowFailure` because the claim is lost
- **THEN** the result is failed

#### Scenario: Apply that ended before the loss
- **WHEN** each step ended with success and the lease ends before the server answers the finish
- **THEN** the launcher sends `succeeded: true` with `leaseLost: true`

#### Scenario: Plan phase
- **WHEN** the claim of a phase is lost and no step that changes resources began
- **THEN** the launcher sends nothing more

### Requirement: Limits of the late result
The launcher SHALL try again after a call with no answer, a 429 or a 5xx, for at most 15 minutes
after the loss. Another answer SHALL end the tries. A stop signal SHALL end the waits, and one last
call goes out.

#### Scenario: Network that comes back
- **WHEN** two late calls get no answer and the third one gets 204
- **THEN** the launcher sends no fourth call

#### Scenario: Refusal
- **WHEN** the server answers `claim-lost`
- **THEN** the launcher sends no other call and ends with the exit code 69

#### Scenario: No network for a long time
- **WHEN** no call gets an answer for 15 minutes
- **THEN** the launcher ends with the exit code 69

### Requirement: Finish of a change while the claim is live
When a step that changes resources began and the finish gets no answer, the launcher SHALL try again
while it holds the claim.

#### Scenario: Server that is away at the finish
- **WHEN** the server does not answer the finish for one minute and the claim is still live
- **THEN** the launcher sends the finish again without `leaseLost`, and ends with the exit code 0 when the server takes it
