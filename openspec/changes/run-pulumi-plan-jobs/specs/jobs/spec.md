## ADDED Requirements

### Requirement: A Pulumi plan job installs the packages and stores the preview

A plan job of a Pulumi stack SHALL run `pulumi install` and then one `pulumi preview` with JSON output, in the directory of its code location. It SHALL store the document of the preview as the readable plan only when the preview ends with exit code 0 and has no diagnostic of severity `error`. It SHALL NOT ask the Pulumi CLI to show secret values, and it SHALL NOT pass `--save-plan` or store an update plan. The plan SHALL have only the part `plan-display` and SHALL NOT have a part `plan-apply`. The readable plan and the saved apply plan SHALL stay distinct. The readable plan SHALL keep the CLI mark `[secret]` for a native Pulumi secret field, and no read or reveal SHALL disclose such a value. The job log SHALL hold the masked messages of the program and of the providers as text lines on success and on failure, including a diagnostic of severity `error` that stopped the preview. When the output is not a readable Pulumi preview, the job log SHALL hold a diagnostic without raw bytes of the output, the job SHALL fail, and the job SHALL have no plan.

#### Scenario: A plan of a new resource
- **WHEN** a developer starts a plan of a stack whose commit adds one resource
- **THEN** the job ends as succeeded, the plan route shows one resource to create, the plan has only the part `plan-display` and no part `plan-apply`, and the state of the stack does not change

#### Scenario: A program that prints a message
- **WHEN** the program prints a line or a provider gives a warning, and the preview succeeds
- **THEN** the job log has the line and the warning as masked text

#### Scenario: A program that fails
- **WHEN** the program of the stack stops with an error during the preview
- **THEN** the job ends as failed, its log has the masked message of the program, and it has no plan

#### Scenario: A secret value of the program
- **WHEN** the program sets a property to a value that it marks as secret
- **THEN** the job log and the readable plan do not hold the value, the readable plan keeps the CLI mark `[secret]`, and a reveal by a person with `unit:read-secrets` does not disclose it

#### Scenario: An unmarked secret of the profile
- **WHEN** the program puts a secret of the profile into a property and does not mark it
- **THEN** the job succeeds, the job log does not hold the secret, the readable plan holds it only as a marked secret value, an ordinary summary or read masks the property and shows it as changed, and a reveal by a person with `unit:read-secrets` shows it

#### Scenario: The preview has an error diagnostic
- **WHEN** the preview document has a diagnostic of severity `error`
- **THEN** the job ends as failed, its log has the masked diagnostic, and it has no plan

#### Scenario: The output is not a readable plan
- **WHEN** the preview writes text that is not a complete readable Pulumi preview document
- **THEN** the job ends as failed, its log has a diagnostic without raw bytes of the output, and it has no plan

#### Scenario: The plan is not a saved apply plan
- **WHEN** a Pulumi plan job succeeds
- **THEN** its plan has only the part `plan-display` and no part `plan-apply`, and an apply cannot use the readable plan as a saved apply plan

## MODIFIED Requirements

### Requirement: The server starts jobs only of a tool that a runner runs

The server SHALL refuse the start of a job of a unit whose tool has no e2e step and no runner that runs its CLI. In this version, the server SHALL start plan jobs of OpenTofu workspaces and of Pulumi stacks. A start of an apply, a destroy or a drift check of a Pulumi stack SHALL fail with 422 and the code `job.unsupported`, SHALL store no job, and SHALL write a denied audit entry. The check SHALL be an allowlist of tools, so that an unknown tool is refused too.

#### Scenario: A plan of a Pulumi stack
- **WHEN** a caller with `unit:run-plan` on a live Pulumi stack starts a plan job of the stack
- **THEN** the planner passes the tool check and the job starts

#### Scenario: A drift check of a Pulumi stack
- **WHEN** a caller with `unit:run-plan` on a live Pulumi stack starts a drift check of the stack
- **THEN** the server answers 422 with the code `job.unsupported`, stores no job, and writes a denied audit entry with the reason "the server cannot start this job"

#### Scenario: An apply of a Pulumi stack
- **WHEN** a caller with `unit:run-apply` on a live Pulumi stack starts an apply of the stack
- **THEN** the server answers 422 with the code `job.unsupported`, stores no job, and writes a denied audit entry with the reason "the server cannot start this job"

#### Scenario: A plan of an OpenTofu workspace
- **WHEN** a caller with `unit:run-plan` on a live OpenTofu workspace starts a plan job of the workspace
- **THEN** the planner passes the tool check and the job starts as before
