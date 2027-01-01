## MODIFIED Requirements

### Requirement: A restore locks a workspace whose apply gave no result

When a restore ends a job whose change of an OpenTofu workspace began, it SHALL lock the workspace in the same transaction. The change can have begun in the backup, or in the live data that the restore replaces. When the live record of the job does not decode, the restore SHALL lock the workspace too. A write-back SHALL get no lock. The lock SHALL name its cause, the restore and the job. Only a force-unlock SHALL end the lock. A later restore SHALL keep it. It SHALL NOT stop an operator who enters maintenance mode without force.

#### Scenario: Apply after the restore

- **GIVEN** a backup that was made after the change of an apply began
- **WHEN** an operator restores it and a second person runs `tofu apply`
- **THEN** the command fails because the workspace is locked, and it passes after a force-unlock

#### Scenario: Change that began only on the live server

- **GIVEN** a backup with a queued apply whose step `apply` began after the backup
- **WHEN** an operator restores the backup
- **THEN** the workspace is locked, the reason of the lock says that the job had begun a change on the live server, and the counts and the audit log have the lock

#### Scenario: Live record that nobody can read

- **GIVEN** a queued apply in the backup, and a live record of that job that does not decode
- **WHEN** an operator restores the backup
- **THEN** the workspace is locked, and the reason of the lock says that the live state could not be read

#### Scenario: Unlock without the right

- **WHEN** a caller without `unit:write-forced` unlocks the workspace
- **THEN** the server refuses the unlock and the lock stays

#### Scenario: Force-unlock by a job

- **WHEN** a job token asks for a force-unlock of a workspace with the lock of a restore, and the check of the route does not stop it
- **THEN** the workspace service refuses the request, the lock stays, and the audit log has one entry with the outcome denied
