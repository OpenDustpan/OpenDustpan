## ADDED Requirements

### Requirement: Keep a state that was not stored
After a step that changes resources, the launcher SHALL look for a new file
`errored.tfstate` in the directory of the step, whatever the end of the step is. It
SHALL upload the file over the job session. The server SHALL seal the file and tie
it to the job, the step and the claim. The server SHALL NOT make a state version from
it without the action of a person.

#### Scenario: Refused last upload
- **WHEN** the server refuses the last state upload of an apply and OpenTofu ends with exit code 1
- **THEN** the job is failed, and it names the kept file with its size and SHA-256

#### Scenario: No file
- **WHEN** an apply ends and the directory of the step has no `errored.tfstate`
- **THEN** the job names no kept file, and the lock is released as before

#### Scenario: File of the source
- **WHEN** the source holds an `errored.tfstate` and the step does not change it
- **THEN** the launcher uploads nothing

#### Scenario: Lost claim
- **WHEN** the claim ended before the upload and the late window is open
- **THEN** the server takes the file from the session of that claim only

#### Scenario: Link in place of the file
- **WHEN** `errored.tfstate` is a link, a pipe, a directory or a file of another user
- **THEN** the launcher does not read it, and the job says that the state is lost

### Requirement: Report a lost state
When the launcher finds the file and the server does not have it, the job SHALL say
that the state is lost, with the reason, and with the size and the SHA-256 when the launcher read
them. A missing answer SHALL count as lost.

#### Scenario: File above the limit
- **WHEN** the file is larger than the limit of a state upload
- **THEN** the job says that the state is lost, with the size, the SHA-256 and the limit

#### Scenario: No answer to the upload
- **WHEN** the launcher gets no answer to the upload
- **THEN** the finish says `lost`, and the hold stays

### Requirement: Stop after a file
After a step left a new file, the launcher SHALL NOT start a later step that changes
resources, and the finish SHALL say failed.

#### Scenario: Two steps that change resources
- **WHEN** the first of them leaves a file and has `allowFailure`
- **THEN** the second does not start, and the job is failed

### Requirement: Hold the workspace
After an apply or a destroy whose last state was not stored, the server SHALL keep the
hold of the workspace. The workspace SHALL name the job and the reason. The server SHALL
refuse each other apply. For a job with an apply claim, it SHALL refuse only an apply that
overlaps that claim. The job SHALL keep its recorded result. The server SHALL send the alert.

#### Scenario: OpenTofu releases its lock
- **WHEN** OpenTofu releases its lock, and the launcher did not upload the file yet
- **THEN** another run does not get the lock

#### Scenario: Disjoint apply
- **WHEN** the job had an apply claim, and another job has a claim that does not overlap it
- **THEN** the other job applies

#### Scenario: Restore
- **WHEN** a person restores a backup that holds a workspace with this hold
- **THEN** the hold and the kept file are there after the restore

#### Scenario: Launcher that dies after the upload
- **WHEN** the server has the file and no finish arrives before the deadline
- **THEN** the outcome is unknown, and the hold ends only with a choice

#### Scenario: Automatic apply after a lost state
- **WHEN** a schedule or a merge starts an apply of that workspace
- **THEN** the server refuses it with a text that names the first job

#### Scenario: Launcher that reports nothing
- **WHEN** the server refused the last state upload of the job and the finish names no file
- **THEN** the hold stays

### Requirement: Release with a choice
A hold with a kept file SHALL end only with a choice, `store` or `refuse`. A choice SHALL
need `unit:write-forced`, and `store` SHALL also need `unit:write`. After an apply claim, a
choice SHALL also need `unit:manage` and a reason. The audit entry SHALL name the choice,
the job, the size and the SHA-256.

#### Scenario: Forced-write switch off
- **WHEN** the state is client-encrypted and a forced-write switch is off
- **THEN** each choice answers 409 with the name of the switch, and changes nothing

#### Scenario: No choice
- **WHEN** a person runs `tofu force-unlock` on that workspace
- **THEN** the server answers 409 with the exact command of each choice, and releases nothing

#### Scenario: Missing right
- **WHEN** the caller has no `unit:write-forced`, or chooses `store` with no `unit:write`
- **THEN** the server answers 403 and writes a denied audit entry

### Requirement: Store the kept file
With `store`, the server SHALL write the file as the next
version with a new lineage and end the hold in one transaction. A client-encrypted
file SHALL be stored as it is, only with the lineage of the current version and a higher
serial.

#### Scenario: Store the file
- **WHEN** a person chooses `store`
- **THEN** the next version has the resources of the file, and the next plan reads it

#### Scenario: First apply
- **WHEN** the workspace has no state version and a person chooses `store`
- **THEN** the first version has the resources of the file, with serial 1

#### Scenario: Client-encrypted file
- **WHEN** the file is client-encrypted, with the lineage of the current version and a higher serial
- **THEN** `store` writes the bytes unchanged, and the next `tofu plan` with the key reads them

#### Scenario: Client-encrypted file that does not follow the current version
- **WHEN** the file is client-encrypted and its lineage or serial does not fit
- **THEN** `store` answers 409 and names the guide section that decrypts the file with OpenTofu

#### Scenario: Newer version
- **WHEN** the current version is not the last one that the job read or wrote
- **THEN** the choice `store` answers 409 and changes nothing

### Requirement: Read the kept file
The download of the file SHALL need the actions of a full state download. The server SHALL refuse a job token. Each download by a person SHALL write an audit
entry of the kind `reveal`. No log SHALL hold the content of the file.

#### Scenario: Job token
- **WHEN** a job token asks for the file, also the token of the same job
- **THEN** the server answers 403 and writes a denied audit entry

#### Scenario: Client-encrypted state
- **WHEN** OpenTofu encrypted the state on the client
- **THEN** the server stores and returns the encrypted bytes, and it never asks for a key

### Requirement: Retention of the kept file
The server SHALL keep the file as long as the record of the job. The server SHALL refuse to
remove a job whose hold is not ended.

#### Scenario: Removal of a job with a hold
- **WHEN** a caller of the store removes a job whose hold is not ended
- **THEN** the store refuses it, and the file stays
