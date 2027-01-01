## MODIFIED Requirements

### Requirement: A restore ends each open job that can change resources

A restore SHALL end each open apply, each open destroy and each open write-back that is not yet in git, in the transaction that makes the restored data live. The job SHALL end `canceled` when no runner had it, and `failed` in each other case, except that a job with a pending cancel whose change did not begin SHALL end `canceled`. When the job was running or canceling in a phase that changes resources, state or the code in git at the time of the swap, or when its change had begun, the job SHALL end `failed` also when the backup holds it as waiting. When the change of the job began, its reason SHALL say that the result is not known. The commit of a write-back is its change. Each ended job SHALL have one audit entry that names it. A plan, a refresh and a drift check SHALL stay open, and SHALL have no field `restored.live`.

#### Scenario: Canceled after the backup

- **GIVEN** a backup with a queued apply that a person canceled after the backup
- **WHEN** an operator restores the backup
- **THEN** the job is `canceled`, no runner can claim it, and its reason says to start a new job

#### Scenario: Backup during an apply

- **GIVEN** a backup that was made after the change of an apply began
- **WHEN** an operator restores the backup
- **THEN** the job is `failed`, and its reason says that the result is not known

#### Scenario: Plan in the backup

- **GIVEN** a backup with a queued plan
- **WHEN** an operator restores the backup
- **THEN** the plan stays queued and runs

#### Scenario: Mark of the restore

- **WHEN** a person reads a job that was open in the backup
- **THEN** the field `restored` names the time of the restore and the state of the job in the backup

#### Scenario: Change that began after the backup

- **GIVEN** a backup with a queued apply, and a runner that began its step `apply` after the backup
- **WHEN** an operator restores the backup
- **THEN** the job is `failed`, its reason names the step and says that the result is not known, and `restored.live` holds the state `running` and the step

#### Scenario: Live record that does not decode

- **GIVEN** a queued apply in the backup, and a live record of that job that does not decode
- **WHEN** an operator restores the backup
- **THEN** the restore succeeds, the job is `failed`, and `restored.live` holds the state `unknown`

#### Scenario: No change ran

- **GIVEN** a backup with a queued apply that no runner had at the time of the swap
- **WHEN** an operator restores the backup
- **THEN** the job is `canceled` and has no field `restored.live`

#### Scenario: Commit that began after the backup

- **GIVEN** a backup with a queued write-back whose commit began after the backup, and whose executor gave it back
- **WHEN** an operator restores the backup
- **THEN** the job is `failed`, its reason names the branch and the trailer of the job, and `restored.live` holds the branch
