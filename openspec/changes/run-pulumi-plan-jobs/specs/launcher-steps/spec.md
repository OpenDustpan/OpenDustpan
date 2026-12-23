## ADDED Requirements

### Requirement: The standard output of a step can be the readable plan

A step of the plan phase with the role `tool` SHALL be able to declare its standard output as the part `plan-display`. The launcher SHALL keep the text in a file with no name and with mode 0600, SHALL accept at most 256 MiB, and SHALL send the standard error to the job log. The launcher SHALL refuse this form for another part, another phase and another role, and for an output that also names a path or a program.

#### Scenario: The step succeeds
- **WHEN** the step ends with the exit code 0
- **THEN** the launcher stores the text as `plan-display`, and the job log has one line with its size and not the text

#### Scenario: The step fails
- **WHEN** the step ends with another exit code
- **THEN** the job log has the text with the masks of the job, and the launcher stores no plan

#### Scenario: Too much text
- **WHEN** the step writes more than 256 MiB
- **THEN** the phase ends as failed with a reason that names the limit, and the launcher stores no plan
