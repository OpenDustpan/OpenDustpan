## ADDED Requirements

### Requirement: nightly-compare-breach

When the nightly job finishes a measurement, the nightly job SHALL compare each of its p50, p95 and max values with the same field of the budget entry in `perf/budgets.json` for that name, with zero tolerance.

#### Scenario: within budget passes
- **WHEN** every measured field is at or below its budget field
- **THEN** the job passes and uploads the measurements as an artifact

#### Scenario: over budget fails and files issue
- **WHEN** a measured p50, p95 or max is greater than the budget field of the same name
- **THEN** the job fails and opens one issue with the measurement name, the suite, the measured value, the budget and the run id

#### Scenario: budget with no measurement fails closed
- **WHEN** a budget entry names a measurement or field that the run did not produce
- **THEN** the job fails with status 2, names the entry in the log and in the job summary, and still changes the issues of the other measurements

#### Scenario: failed fault test
- **WHEN** a Toxiproxy fault test fails
- **THEN** the job fails and opens one issue for that test, because the budget for its failures is 0 from the start

#### Scenario: unit mismatch fails closed
- **WHEN** a budget entry names a unit that differs from the unit of the measurement
- **THEN** the job fails with no regression issue and the log names the measurement

#### Scenario: duplicate budget key fails closed
- **WHEN** the budget file holds a key twice, also when only the case of the letters differs
- **THEN** the job fails with no regression issue and the log names the key

#### Scenario: budget with one field
- **WHEN** a budget entry holds only `max` and the measurement has a p50
- **THEN** the p50 is record-only and does not breach

### Requirement: nightly-compare-first-run

If a measurement or a measured field has no budget entry, then the nightly job SHALL treat it as record-only and upload the measured values without opening a regression issue.

#### Scenario: first run records values
- **WHEN** `perf/budgets.json` has no entry for a measurement
- **THEN** the job passes, uploads the measurements and files no regression issue

### Requirement: nightly-infra-failure

If a suite ends without a readable report, then the nightly job SHALL fail the run without opening a regression issue.

#### Scenario: no measurement means no regression issue
- **WHEN** a suite ends without a measurement because a service container, the harness, a timeout, a cancellation, a report that cannot be read or an upload failed
- **THEN** the job fails with no regression issue and the log names the failed container or step

#### Scenario: issue call fails
- **WHEN** a call to the issue API of GitHub fails
- **THEN** the job fails, keeps the measurements artifact, still tries to report each other breach, closes no issue after the failed call, and the log names the number of breaches

#### Scenario: suite lost a part
- **WHEN** the report of a suite has no second instance, no journal timings, too few goroutine or heap samples, a figure of 0 in the load report, or no CLI run that passed at the end of the soak run
- **THEN** the job fails with no regression issue and the log names the missing part

#### Scenario: empty measurements file
- **WHEN** the measurements file of one suite is empty and the files of the other suites are not
- **THEN** the job fails with no regression issue and the log names the file

#### Scenario: soak run fails for another reason than its own rule
- **WHEN** `make soak` fails and its report does not say that a rule of the soak run failed, or its output or the log of its server shows a data race, a panic or a fatal error
- **THEN** the soak job fails and gives no measurements

### Requirement: nightly-issue-dedup

While a regression issue for a measurement stays open, the nightly job SHALL add a comment on a repeat breach and close the issue on recovery. The issue title is exactly `[nightly-perf] <name>`, matched by string equality, and the author of the issue is the GitHub Actions app.

#### Scenario: repeat breach comments
- **WHEN** a measurement breaches while its regression issue is open
- **THEN** the job adds a comment with the new numbers and opens no second issue

#### Scenario: recovery closes issue
- **WHEN** a measurement returns within its budget while its issue is open
- **THEN** the job closes the issue and then adds a recovery comment

#### Scenario: near-match title
- **WHEN** an open issue has a title that differs from the exact title in case, spaces or extra text
- **THEN** the job treats it as another issue and opens a new one

#### Scenario: issue of another author
- **WHEN** a person or another app has an open issue with the exact title
- **THEN** the job does not comment on it and does not close it, and a breach opens a new issue

#### Scenario: author filter fails
- **WHEN** the filtered list of GitHub holds an issue with the exact title and another author
- **THEN** the job fails, opens no issue for that measurement and closes none

#### Scenario: repeated run
- **WHEN** a person repeats an old workflow run
- **THEN** the job changes no issue, and the log names the command that starts a new run

#### Scenario: full issue list
- **WHEN** the repository has more pages of open issues of the job than the job reads
- **THEN** the job fails and opens no issue for that measurement

#### Scenario: incomplete issue list
- **WHEN** an entry of the issue list has no positive number, title, author or open state
- **THEN** the job fails and opens no issue for that measurement

#### Scenario: token in an answer
- **WHEN** an answer of GitHub that the job refuses holds the token in its status line, a header or its body
- **THEN** the log shows the error without the token

### Requirement: nightly-schedule

Where the nightly workflow runs, the nightly job SHALL run the load, soak and Toxiproxy fault suites on a nightly schedule and on manual dispatch, and never on a pull request.

#### Scenario: nightly and manual dispatch
- **WHEN** the schedule fires or a person runs `gh workflow run nightly-perf.yml`
- **THEN** the load, soak and fault jobs start on service containers

#### Scenario: shared storage for load
- **WHEN** the nightly load job starts
- **THEN** both server instances use the same PostgreSQL database and the same bucket on the S3 service
- **AND** a failure to create the bucket stops the job before the harness runs or any issue changes

#### Scenario: not on a pull request
- **WHEN** a pull request runs checks
- **THEN** the nightly-perf workflow does not run

#### Scenario: fork pull request
- **WHEN** a pull request comes from a fork
- **THEN** the nightly-perf workflow does not run, uses no secret and writes no budget
