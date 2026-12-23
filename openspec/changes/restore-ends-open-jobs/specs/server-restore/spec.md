## ADDED Requirements

### Requirement: A restore locks a workspace whose apply gave no result

When a restore ends a job whose change of an OpenTofu workspace began, it SHALL lock the workspace in the same transaction. The lock SHALL name the restore and the job. Only a force-unlock SHALL end the lock. A later restore SHALL keep it. It SHALL NOT stop an operator who enters maintenance mode without force.

#### Scenario: Apply after the restore

- **GIVEN** a backup that was made after the change of an apply began
- **WHEN** an operator restores it and a second person runs `tofu apply`
- **THEN** the command fails with the lock and its reason, and it passes after a force-unlock

#### Scenario: Unlock without the right

- **WHEN** a caller without `unit:write-forced` unlocks the workspace
- **THEN** the server refuses the unlock and the lock stays

### Requirement: The restore answer counts the jobs and the locks

The answer of a restore SHALL give the count of the jobs that it ended before their change, of the jobs that it ended after their change began, and of the workspaces that stay locked by a restore. It SHALL leave the counts out when all are 0. A restore that fails after its swap SHALL give them too.

#### Scenario: Restore during an apply

- **WHEN** a restore ends 1 queued apply and 1 apply whose change began
- **THEN** the answer holds `jobs` with 1 canceled, 1 failed and 1 locked workspace
