## ADDED Requirements

### Requirement: The fetch finds the content that a snapshot does not have

When the server gets the pack of a commit, it SHALL count the submodules and the Git LFS files of the commit, and SHALL record the counts and at most 50 paths in the transaction that makes the snapshot ready.

#### Scenario: A commit with a submodule
- **WHEN** a commit has one submodule and no Git LFS file, and `failOnDenied` is `false`
- **THEN** the snapshot is ready, and its record has the counts 1 and 0 and the path of the submodule.

#### Scenario: A complete commit
- **WHEN** a commit has no submodule and no Git LFS file
- **THEN** the record has two zero counts and no path.

#### Scenario: A path with a control character
- **WHEN** the path of a submodule has a line feed
- **THEN** the record has the path in its quoted form.

#### Scenario: A pack that is not correct
- **WHEN** the pack has an object whose content does not match its ID, or a tree above a limit
- **THEN** the snapshot is not ready, the fetch fails for good, and no temporary file stays.

### Requirement: failOnDenied fails only a commit with denied content

With `failOnDenied`, the fetch SHALL fail when the commit has a submodule or a Git LFS file that the filter does not allow, and SHALL NOT fail for any other commit.

#### Scenario: A commit without such content
- **WHEN** `failOnDenied` is `true`, and the commit has no submodule and no Git LFS file
- **THEN** the snapshot is ready and the job runs.

#### Scenario: A commit with a submodule that is not allowed
- **WHEN** `failOnDenied` is `true`, and the commit has a submodule
- **THEN** the job fails before its first step, and the reason has the counts and the path.

#### Scenario: Content that the filter allows
- **WHEN** the filter has a pattern in `submodules`, and the commit has a submodule
- **THEN** the job fails before its first step, and the reason says that this server release cannot get submodules.

### Requirement: The person who approves sees the missing code

The server SHALL store the record of the snapshot with the end of each phase of a job with a commit. The job answer SHALL give the counts of each phase. The plan summary SHALL give the counts and the paths of its plan phase, in the same answer as the plan binding. A phase with no record SHALL show `null`.

#### Scenario: The plan summary names the paths
- **WHEN** a person reads the summary of a plan that ran with one missing submodule
- **THEN** each page of the answer has the counts and the path.

#### Scenario: The snapshot is gone
- **WHEN** the retention deleted the snapshot, and the plan still exists
- **THEN** the plan summary still has the counts and the path.

#### Scenario: A reader of the job who cannot read the plan
- **WHEN** a person holds the right to read the job, and not the right to read the plan
- **THEN** the job answer has the counts and no path, and the plan summary refuses the person.

#### Scenario: The command shows it first
- **WHEN** a person runs `opendustpan job plan` for such a plan
- **THEN** the output has the counts, the paths and the name `failOnDenied` before the first change.

#### Scenario: A redacted plan
- **WHEN** the plan is redacted
- **THEN** the counts stay, and no answer gives a path.
