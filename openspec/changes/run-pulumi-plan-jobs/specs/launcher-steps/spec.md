## ADDED Requirements

### Requirement: The standard output of a step can be the readable plan

A step of the plan phase with the role `tool` SHALL be able to declare its standard output as the part `plan-display`. The launcher SHALL keep the text in a file with no name and with mode 0600, SHALL accept at most 256 MiB, and SHALL send the standard error to the job log. The launcher SHALL refuse this form for another part, another phase and another role, and for an output that also names a path or a program.

#### Scenario: The step succeeds
- **WHEN** the step ends with the exit code 0
- **THEN** the launcher stores the text as `plan-display`, and the job log has the messages of the preview with the masks of the job, one line with the size, and not the document

#### Scenario: The step fails
- **WHEN** the step ends with another exit code
- **THEN** the job log has the messages of the preview with the masks of the job and not the document, and the launcher stores no plan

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

For a job that got secrets from a profile, the launcher SHALL mark each value of the preview that contains one of these secrets as a secret value of Pulumi, before it stores the preview as `plan-display`. It SHALL use the same rules as the job log for the texts that count. It SHALL replace the secret in a name, for example a URN or an ID, with `[masked]`. It SHALL NOT change another value. When it cannot read or mark the whole document, it SHALL store no plan and SHALL end the phase as failed, with a reason that does not hold the secret.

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
- **WHEN** the document is not a complete preview, or has more than 64 MiB
- **THEN** the launcher stores no plan, and the phase ends as failed with a reason that holds no text of the document
