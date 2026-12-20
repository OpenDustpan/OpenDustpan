## ADDED Requirements

### Requirement: The server starts jobs only of a tool that a runner runs

The server SHALL refuse the start of a job of a unit whose tool has no e2e step and no runner that runs its CLI. In this version, the server SHALL start jobs only of OpenTofu workspaces. A start of a job of a Pulumi stack SHALL fail with 422 and the code `job.unsupported`, SHALL store no job, and SHALL write a denied audit entry. The check SHALL be an allowlist of tools, so that an unknown tool is refused too.

#### Scenario: A plan of a Pulumi stack
- **WHEN** a caller with `unit:run-plan` on a live Pulumi stack starts a plan job of the stack
- **THEN** the server answers 422 with the code `job.unsupported`, stores no job, and writes a denied audit entry with the reason "the server cannot start this job"

#### Scenario: A plan of an OpenTofu workspace
- **WHEN** a caller with `unit:run-plan` on a live OpenTofu workspace starts a plan job of the workspace
- **THEN** the planner passes the tool check and the job starts as before
