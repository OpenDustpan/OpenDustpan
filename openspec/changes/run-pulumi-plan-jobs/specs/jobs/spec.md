## ADDED Requirements

### Requirement: A Pulumi plan job installs the packages and stores the preview

A plan job of a Pulumi stack SHALL run `pulumi install` and then one `pulumi preview` with JSON output, in the directory of its code location. It SHALL store the document of the preview as the readable plan. It SHALL NOT ask the Pulumi CLI to show secret values, and it SHALL NOT store an update plan.

#### Scenario: A plan of a new resource
- **WHEN** a developer starts a plan of a stack whose commit adds one resource
- **THEN** the job ends as succeeded, the plan route shows one resource to create, and the state of the stack does not change

#### Scenario: A program that prints a message
- **WHEN** the program prints a line or a provider gives a warning, and the preview succeeds
- **THEN** the job log has the line and the warning as text

#### Scenario: A program that fails
- **WHEN** the program of the stack stops with an error during the preview
- **THEN** the job ends as failed, its log has the message of the program, and it has no plan

#### Scenario: A secret value of the program
- **WHEN** the program sets a property to a value that it marks as secret
- **THEN** the job log and the readable plan do not hold the value

## MODIFIED Requirements

### Requirement: The server starts jobs only of a tool that a runner runs

The server SHALL refuse the start of a job of a unit whose tool has no e2e step and no runner that runs its CLI. In this version, the server SHALL start plan jobs of OpenTofu workspaces and of Pulumi stacks. A start of an apply, a destroy or a drift check of a Pulumi stack SHALL fail with 422 and the code `job.unsupported`, SHALL store no job, and SHALL write a denied audit entry. The check SHALL be an allowlist of tools, so that an unknown tool is refused too.

#### Scenario: A plan of a Pulumi stack
- **WHEN** a caller with `unit:run-plan` on a live Pulumi stack starts a plan job of the stack
- **THEN** the planner passes the tool check and the job starts

#### Scenario: A drift check of a Pulumi stack
- **WHEN** a caller with `unit:run-plan` on a live Pulumi stack starts a drift check of the stack
- **THEN** the server answers 422 with the code `job.unsupported`, stores no job, and writes a denied audit entry with the reason "the server cannot start this job"

#### Scenario: A plan of an OpenTofu workspace
- **WHEN** a caller with `unit:run-plan` on a live OpenTofu workspace starts a plan job of the workspace
- **THEN** the planner passes the tool check and the job starts as before
