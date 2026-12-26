## ADDED Requirements

### Requirement: The end of a phase reports the missing code

When a launcher ends a phase after its checkout, it SHALL report the number of submodules and of Git LFS files whose content it did not write, and at most 50 of their paths. The server SHALL store the counts in the transaction that ends the phase, and the paths only for a plan phase that succeeded.

#### Scenario: A commit with a submodule
- **WHEN** a commit has one submodule that the source does not have, and its plan phase succeeds
- **THEN** the record of the phase has the count 1 for submodules, the count 0 for Git LFS files, and the path of the submodule.

#### Scenario: A complete commit
- **WHEN** the launcher wrote the content of every entry of the commit
- **THEN** the record of the phase has two zero counts and no path.

#### Scenario: A success with no report
- **WHEN** a launcher ends a plan phase of a job with a commit with success, and the report is absent
- **THEN** the server answers 400 `invalid`, the job is failed with a reason that tells to update the launcher, and the audit log has an entry with the reason `missing-code-absent`.

#### Scenario: A success with no report under a lost claim
- **WHEN** another claim replaced the claim of that launcher
- **THEN** the server answers 409 `claim-lost`, and the phase does not change.

#### Scenario: A hostile report
- **WHEN** a report has a negative count, 51 paths, more paths of a kind than its count, an unknown kind, or a path that is not printable ASCII
- **THEN** the server answers 400 `invalid`, stores nothing and writes an audit entry with the reason `missing-code-invalid` and no path.

#### Scenario: The longest paths
- **WHEN** a commit has 50 submodules, each with a path of 4,096 bytes with control characters
- **THEN** the launcher sends each path in its short form, and the phase succeeds.

#### Scenario: A phase that did not store a plan
- **WHEN** a plan phase fails, or an apply phase ends
- **THEN** its record has the counts and no path.

#### Scenario: A new plan for the same job
- **WHEN** the state changed and the job plans again
- **THEN** the record of the old plan is gone, and the end of the new phase writes a new one.

### Requirement: The person who approves sees the missing code

The job answer SHALL give the status of the report and the counts for each phase. The plan summary and the reveal of a plan SHALL give the status, the counts and the paths of the plan phase, in the same answer as the plan binding. The status SHALL tell a job with no commit from a phase with no report.

#### Scenario: The plan summary names the paths
- **WHEN** a person reads the summary of a plan that ran with one missing submodule
- **THEN** each page of the answer has the counts and the path.

#### Scenario: A job with no code from Git
- **WHEN** a plan job has no commit
- **THEN** the status is `no-commit`, and `opendustpan job plan` says that the job had no code from Git.

#### Scenario: A write-back job
- **WHEN** a person reads a job with a deliver phase
- **THEN** that phase has no field for missing code.

#### Scenario: An answer that the command does not know
- **WHEN** the plan summary has no field for missing code, or an unknown status
- **THEN** `opendustpan job plan` says that the launcher did not report if the code was complete.

#### Scenario: No report
- **WHEN** the plan is from before this change
- **THEN** the status is `not-reported`, and `opendustpan job plan` says that the launcher did not report if the code was complete.

#### Scenario: A reader of the job who cannot read the plan
- **WHEN** a person holds the right to read the job, and not the right to read the plan
- **THEN** the job answer has the counts and no path, and the plan summary refuses the person.

#### Scenario: The command shows it first
- **WHEN** a person runs `opendustpan job plan` for a plan with missing code
- **THEN** the output has the counts, the paths and the text that the plan can be wrong, before the first change.

#### Scenario: A redacted plan
- **WHEN** the plan is redacted
- **THEN** the counts stay, and no answer gives a path.
