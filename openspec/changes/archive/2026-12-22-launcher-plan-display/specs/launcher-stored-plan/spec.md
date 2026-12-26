## ADDED Requirements

### Requirement: Store the output of a program
A step of a plan phase SHALL be able to declare the output `plan-display` with an
argument list in place of a path. After the last step that declares an output
ended with success, the launcher SHALL run that program as the user of the steps,
with no credentials, and store its standard output as the part. It SHALL NOT write
the standard output or the error output of the program to a log. The log of the
step SHALL name the program, the size and the SHA-256. The launcher SHALL remove
the credential files of the step before the program starts. The step and
the program together SHALL have the timeout of the step.

#### Scenario: Readable plan of an OpenTofu job
- **WHEN** the plan step of an OpenTofu job ends with success
- **THEN** the launcher runs `tofu show -json tfplan`, the stored plan has the parts `plan-apply` and `plan-display`, and the log of the step holds no content of the readable plan

#### Scenario: No complete output
- **WHEN** the program fails, writes nothing, writes more than 268435456 bytes, or the launcher does not read the end of its output
- **THEN** the server stores no plan, the phase fails with a reason that names the output, and no later step starts

#### Scenario: Full disk
- **WHEN** the launcher cannot write the output of the program to its work directory
- **THEN** it reads the output to its end, stores no plan, and fails the phase with the reason `the launcher could not write output "plan-display" to its work directory`

#### Scenario: Step that leaves too little time
- **WHEN** the program does not end in the time that its step has left
- **THEN** the launcher stops the program, stores no plan, and fails the phase

#### Scenario: Credential files that stay
- **WHEN** the launcher cannot remove the credential files of the step
- **THEN** no program starts and the phase fails

#### Scenario: Cancel during the program
- **WHEN** the job is canceled while the program runs
- **THEN** the launcher ends the program and stores no plan

### Requirement: Refuse a hostile program
The server SHALL refuse a step, and the launcher SHALL refuse it again before its
program starts, when an output that is not `plan-display` names a program, when an
output has a path and a program, and when the program is not a bare name or a clean
absolute path. The launcher SHALL make the same check at the start of the program,
so that it also holds for a step that an earlier launcher ran. A unit setting SHALL
NOT hold a program for an output.

#### Scenario: Program for the plan to apply
- **WHEN** an assignment declares `plan-apply` with a program
- **THEN** no program starts and the phase fails with the reason `the program of output "plan-apply" is not valid`
