# launcher-stored-plan Specification

## Purpose
The launcher stores the plan that a plan phase makes, and gives exactly that plan
to the apply phase of the same job. The capability stops at the bytes of the
plan: it does not read the resources in it, register an apply claim, or decide
whether the apply can start.

## Requirements

### Requirement: Store the plan of a plan phase
After the last step of a plan phase that declares an output ended with success,
the launcher SHALL upload each declared output and commit them as one plan. It
SHALL fail the phase, and start no later step, when the server did not store the
plan. The log of that step SHALL name the kind, the size and the SHA-256 of each
part.

#### Scenario: Two outputs
- **WHEN** two steps of a plan phase each declare one output and both steps succeed
- **THEN** the launcher sends one commit with both parts after the second step, and before the end of that step

#### Scenario: No plan file
- **WHEN** a plan step ends with success and left no file at the path of its output
- **THEN** the phase fails with the reason `the phase left no output "<kind>" at "<path>"`, and no later step starts

#### Scenario: State changed
- **WHEN** a state write landed after the claim of the plan phase
- **THEN** the server stores no plan and fails the phase, and the launcher sends no finish and ends with the exit code 69

#### Scenario: Failed plan step
- **WHEN** a plan step fails
- **THEN** the launcher uploads nothing

### Requirement: Refuse a hostile output
The launcher SHALL refuse a step, before its program starts, when the step
declares an output in a phase that is not a plan phase, an output of an unknown
kind, a path that is not inside the checkout, or a kind that the phase declares
twice. It SHALL upload only a regular file that the user of the steps owns, that
is inside the checkout and has at most 268435456 bytes.

#### Scenario: Link out of the checkout
- **WHEN** the plan step leaves a link to a file outside the checkout at the path of its output
- **THEN** the launcher uploads nothing and the phase fails

### Requirement: Apply exactly the stored plan
Before each step of an apply phase with a plan, the launcher SHALL compare the
size and the SHA-256 of the file at `applyPath` with the part `plan-apply` of the
assignment. When no file exists, it SHALL first write the part from the server to
a new file with mode 0600 that the user of the steps owns. When anything differs,
it SHALL start no step, fail the phase and write a refusal record.

#### Scenario: Same plan in both phases
- **WHEN** the configuration changed between the plan phase and the apply phase of a job
- **THEN** the apply step applies the plan of the plan phase, and both phases log the same SHA-256

#### Scenario: Other content from the server
- **WHEN** the server sends a part with another SHA-256 than the assignment
- **THEN** no step starts and the phase fails

#### Scenario: Step changes the plan
- **WHEN** a step of the apply phase changes the plan file
- **THEN** the next step does not start, and the phase fails with the reason `the file "<path>" is not the plan of the plan phase`

#### Scenario: Claim lost during the check
- **WHEN** the claim is lost, or a cancel or a stop signal comes, while the launcher reads or checks the plan
- **THEN** the step does not start, also when the plan is correct

#### Scenario: Claim lost before the start
- **WHEN** the claim is lost after the launcher read the plan and before the program starts
- **THEN** the program does not start

#### Scenario: Other file at the path
- **WHEN** the checkout already holds another file, a link or a pipe at `applyPath`
- **THEN** the launcher does not overwrite it, no step starts and the phase fails

### Requirement: Name the path of the plan
The assignment of an apply phase with a plan SHALL hold `plan.applyPath`: the path
of the one output `plan-apply` that the steps of the plan phase declare. The server
SHALL leave it out when the plan phase declares no such output, more than one, or
a path that is not inside the checkout. The launcher SHALL refuse a plan with no
valid path.

#### Scenario: Declared output
- **WHEN** the plan phase of the job declares the output `plan-apply` at `tfplan`
- **THEN** the assignment of the apply phase holds `"applyPath": "tfplan"`

#### Scenario: Two declared outputs
- **WHEN** the plan phase declares `plan-apply` two times
- **THEN** the assignment has no `applyPath`, and the launcher starts no step

### Requirement: Open the plan as the step user
With a step user, the launcher SHALL open and create the plan file only through the
step child, which runs as the step user. It SHALL accept exactly one descriptor
from the child, and only of a regular file that the step user owns.

#### Scenario: File of the step user
- **WHEN** the plan step wrote a plan file with mode 0600 as the step user
- **THEN** the launcher uploads it without more capabilities than CAP_SETUID and CAP_SETGID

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

#### Scenario: Credential files that the step moved
- **WHEN** the step moved its directory, or a file of it, to another place in the step root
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
