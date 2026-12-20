# job-artifact-sweep Specification

## Purpose
The job artifact sweep deletes the plan and log blobs of runner jobs that no row names and that are older than the grace period. This capability covers which jobs each run of the schedule `job.artifact-sweep` reads, and how the walk of all jobs keeps its place between runs. It does not cover the delete rules of one job or the guard of backups and restores.

## Requirements

### Requirement: The artifact sweep walks every job over a number of runs

The schedule `job.artifact-sweep` SHALL sweep, in each run, the jobs that have not ended, the jobs whose state changed in the last 25 hours, and a walk of at most 2,000 jobs of all jobs, newest first, from the stored place. The run SHALL store the ID of the last job that its walk read, and SHALL store no place when the walk reached the oldest job.

#### Scenario: The walk continues where it stopped
- **WHEN** a run stops its walk at the page cap with jobs left
- **THEN** the run stores the last job that it read, and the walk of the next run starts after that job

#### Scenario: The walk reaches the oldest job
- **WHEN** the walk of a run reads the oldest job
- **THEN** the run stores no place, and the walk of the next run starts at the newest job

#### Scenario: A job that ended before the first run
- **WHEN** a job ended more than 25 hours before a run and has orphan blobs older than the grace period
- **THEN** a walk reads the job and deletes the orphan blobs

### Requirement: The place of the walk is a job ID or nothing

The store SHALL refuse a place that is not a job ID with `job.ErrInvalid` and store nothing. A stored value that is not a job ID SHALL read as `job.ErrDamaged`. The sweep SHALL start the walk at the newest job for a place that is not a job ID and SHALL record the reason in the step output and the audit entry.

#### Scenario: A damaged place
- **WHEN** the stored place is not a job ID
- **THEN** the walk starts at the newest job, and the run records `walkRestarted` with the reason

#### Scenario: A restore
- **WHEN** a restore completes
- **THEN** no place is stored, and the next walk starts at the newest job
