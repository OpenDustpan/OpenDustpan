## ADDED Requirements

### Requirement: The end of a plan phase reports the missing code

When a launcher ends a phase of a job with a commit, it SHALL report the number of submodules and of Git LFS files whose content it did not write, and at most 50 of their paths. The server SHALL store the report in the transaction that ends the phase.

#### Scenario: A commit with a submodule
- **WHEN** a commit has one submodule that the source does not have, and its plan phase succeeds
- **THEN** the record of the phase has the count 1 for submodules, the count 0 for Git LFS files, and the path of the submodule.

#### Scenario: A complete commit
- **WHEN** the launcher wrote the content of every entry of the commit
- **THEN** the record of the phase has two zero counts and no path.

#### Scenario: A success with no report
- **WHEN** a launcher ends a plan phase of a job with a commit with success, and the report is absent
- **THEN** the server answers 400 `invalid`, and the phase does not succeed.

#### Scenario: A hostile report
- **WHEN** a report has a negative count, 51 paths, more paths than the counts say, an unknown kind, or a path with a line feed
- **THEN** the server answers 400 `invalid`, stores nothing and writes an audit entry.

#### Scenario: A path with a control character
- **WHEN** the path of a submodule in the commit has a line feed
- **THEN** the launcher sends the path in its quoted form, and the server accepts the report.

### Requirement: The person who approves sees the missing code

The job answer SHALL give the counts of each phase. The plan summary SHALL give the counts and the paths of its plan phase, in the same answer as the plan binding. A phase with no report SHALL show `null`.

#### Scenario: The plan summary names the paths
- **WHEN** a person reads the summary of a plan that ran with one missing submodule
- **THEN** each page of the answer has the counts and the path.

#### Scenario: A reader of the job who cannot read the plan
- **WHEN** a person holds the right to read the job, and not the right to read the plan
- **THEN** the job answer has the counts and no path, and the plan summary refuses the person.

#### Scenario: The command shows it first
- **WHEN** a person runs `opendustpan job plan` for such a plan
- **THEN** the output has the counts, the paths and the text that the plan can be wrong, before the first change.

#### Scenario: A redacted plan
- **WHEN** the plan is redacted
- **THEN** the counts stay, and no answer gives a path.
