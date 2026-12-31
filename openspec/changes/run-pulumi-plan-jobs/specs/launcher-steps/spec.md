## ADDED Requirements

### Requirement: The standard output of a step can be the readable plan

Only the server-declared Pulumi `preview` step of a plan job with the role `tool` SHALL be able to declare its standard output as the part `plan-display`. The launcher SHALL keep the text in a file with no name and with mode 0600, SHALL accept at most 256 MiB of standard output, and SHALL send the standard error to the job log. The launcher SHALL refuse this form for another tool, another part, another phase and another role, for a custom step, and for an output that also names a path or a program. The form SHALL produce only the part `plan-display`. It SHALL NOT produce or supply the part `plan-apply`. The two parts SHALL stay distinct. The launcher SHALL store the text as `plan-display` only when the step ends with the exit code 0, the text is a complete readable Pulumi preview with no diagnostic of severity `error`, and, when the job has secrets of a profile to mark, the document has at most 64 MiB. The 64 MiB limit is separate from the 256 MiB capture limit.

#### Scenario: The step succeeds
- **WHEN** the step ends with the exit code 0, its standard output is a complete readable Pulumi preview with no diagnostic of severity `error`, and the text is at most 256 MiB, or at most 64 MiB when the job has secrets of a profile to mark
- **THEN** the launcher stores the text as `plan-display`, a caller with `job:read-plans` can read it, the job log has the masked messages of the program and of the providers as text lines and one line with the size, and the job log does not hold the document

#### Scenario: The step fails
- **WHEN** the step ends with another exit code
- **THEN** the job log has the masked messages of the program and of the providers, including a diagnostic of severity `error`, and not the document, and the launcher stores no plan

#### Scenario: The preview has an error diagnostic
- **WHEN** the document has a diagnostic of severity `error`, for example the message that stopped the preview
- **THEN** the job log has the masked diagnostic as text, the launcher stores no plan, and the step fails also when the exit code is 0

#### Scenario: The output is not a readable plan
- **WHEN** the standard output is not a complete readable Pulumi preview document, for example not JSON, a truncated document or another JSON document
- **THEN** the job log has a diagnostic that says the output is not a readable plan and holds no raw bytes of the output, the step fails, and the launcher stores no plan

#### Scenario: The standard-output form is refused
- **WHEN** a step of another tool, another part, another phase, another role or a custom step declares the standard-output form, or an output names the standard output and a path or a program
- **THEN** the server refuses the start, and the launcher refuses the assignment before the step starts

#### Scenario: The plan is not a saved apply plan
- **WHEN** a Pulumi plan job succeeds
- **THEN** the plan has only the part `plan-display`, has no part `plan-apply`, and an apply cannot use the readable plan as a saved apply plan

#### Scenario: The step does not end by itself
- **WHEN** a timeout, a cancel or a stop signal ends the step
- **THEN** the launcher stores no plan, also when the text is a complete document

#### Scenario: The claim is lost
- **WHEN** the claim ends while the step runs
- **THEN** the launcher sends neither a message nor a plan

#### Scenario: Too much text
- **WHEN** the step writes more than 256 MiB
- **THEN** the phase ends as failed with a reason that names the limit, and the launcher stores no plan

### Requirement: The launcher marks the secrets of a profile in a Pulumi preview

For a job that got secrets from a profile, the launcher SHALL mark each value of the preview that contains an unmarked secret of the profile as a secret value of Pulumi, before it stores the preview as `plan-display`. It SHALL leave each native Pulumi secret field that the CLI marks as secret unchanged. It SHALL use the same rules as the job log for the texts that count. It SHALL replace the secret in a name, for example a URN or an ID, with `[masked]`. It SHALL NOT change another value. When it cannot read or mark the whole document, it SHALL store no plan and SHALL end the phase as failed, with a reason that does not hold the secret.

#### Scenario: A native Pulumi secret field
- **WHEN** the program sets a property to a value that it marks as secret
- **THEN** the readable plan keeps the CLI mark `[secret]`, the job log and the readable plan do not hold the value, the server masks the value, and a reveal by a person with `unit:read-secrets` does not disclose it

#### Scenario: The program does not mark the secret
- **WHEN** a program puts a secret of the profile into a property as plain text, and the property changes
- **THEN** the plan summary shows the property as masked and changed, and a reveal by a person with `unit:read-secrets` shows the value

#### Scenario: The secret is in a longer text or in a key
- **WHEN** a property contains the secret inside a URL, or a map has a key that contains it
- **THEN** the plan summary masks the whole property or the whole map

#### Scenario: The secret is in a name
- **WHEN** the names of two resources contain the secret
- **THEN** the plan summary shows `[masked]` in place of the secret in each name, and lists each step on its own row

#### Scenario: The document cannot be marked
- **WHEN** the document is not a complete preview, is unparseable, or has more than 64 MiB, also when it is within the 256 MiB capture limit
- **THEN** the launcher stores no plan, and the phase ends as failed with a reason that holds no text of the document
