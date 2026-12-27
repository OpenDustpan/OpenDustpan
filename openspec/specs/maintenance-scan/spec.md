# maintenance-scan Specification

## Purpose

The scan of the active work finds the updates that run now, so that maintenance mode waits for them. It reads them in a way that keeps the read count flat as the number of stacks grows.

## Requirements

### Requirement: Flat read count of the active work scan

The scan of the active work SHALL read the running updates of a namespace with one store read, so that the number of reads does not grow with the number of stacks.

#### Scenario: Restore on 3 and on 30 stacks
- **WHEN** a restore runs on an installation with 3 stacks and on one with 30 stacks
- **THEN** both runs make the same number of maintenance reads

### Requirement: A job that changes resources stops the entry

The entry of maintenance mode without `force`, from normal mode, SHALL answer 409 with the error code `maintenance.active-work` while a job is `running` or `canceling` in a phase that changes resources. The answer SHALL name each such job with its unit and its phase, and SHALL give the ways out. A restore without `--force` and the approval of a change of the audit chain SHALL follow the same rule. A plan phase, and a job that no executor has claimed, SHALL NOT stop the entry.

#### Scenario: An apply runs
- **WHEN** an operator enters maintenance mode without `force` while a runner holds an apply phase
- **THEN** the server answers 409, names the job, and stays in normal mode

#### Scenario: The lease of the runner ended
- **WHEN** the lease of an apply phase ended and the server has not stored the end of the job
- **THEN** the job still stops the entry

#### Scenario: A plan runs
- **WHEN** an operator enters maintenance mode without `force` while a runner holds a plan phase
- **THEN** the server enters maintenance mode

#### Scenario: The jobs cannot be read
- **WHEN** the server cannot list the jobs, before or after it writes the state
- **THEN** the entry without `force` fails, and the server moves back to normal mode if it can write the state

#### Scenario: Maintenance mode is on already
- **WHEN** an operator enters maintenance mode again while a job changes resources
- **THEN** the server answers 200 and names the job in `jobsLeft`

### Requirement: A forced entry names the jobs that it leaves

The entry with `force` SHALL go on while a job changes resources. The answer SHALL name each such job in `jobsLeft`, and the audit log SHALL hold one entry of the installation that names who entered and the jobs. An entry that finds maintenance mode on SHALL write no such audit entry. A restore with `--force`, or one that finds maintenance mode on, SHALL write one audit entry for each such job.

#### Scenario: Force during an apply
- **WHEN** an operator enters maintenance mode with `force` while a runner holds an apply phase
- **THEN** the server enters maintenance mode, and the answer and the audit log name the job

### Requirement: No claim passes between the scan and maintenance mode

A claim that starts at the same moment as maintenance mode SHALL either be refused before the executor gets its phase, or SHALL be in the list of the active jobs that the entry reads.

#### Scenario: Claim and entry at the same moment
- **WHEN** one instance claims an apply phase while another instance enters maintenance mode
- **THEN** the claim answers that the installation is in maintenance mode, or the entry finds the job
