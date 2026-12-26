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
- **THEN** the job names no kept file, and the hold ends with the result

#### Scenario: File of the source
- **WHEN** the source holds an `errored.tfstate` and the step does not change it
- **THEN** the launcher uploads nothing

#### Scenario: Lost claim
- **WHEN** the claim ended before the upload and the late window is open
- **THEN** the server takes the file from the session of that claim only

#### Scenario: Link in place of the file
- **WHEN** `errored.tfstate` is a link, a pipe, a directory or a file of another user
- **THEN** the launcher does not read it, and the job says that the state is lost

#### Scenario: File after a force-unlock
- **WHEN** a person released the workspace before the file arrives, and the late window is open
- **THEN** the server keeps the file for reading, and a store of it answers 409

### Requirement: Report a lost state
When the launcher finds the file and the server does not have it, the job SHALL say
that the state is lost, with the reason, and with the size and the SHA-256 when the launcher read
them. A missing answer SHALL count as lost.

#### Scenario: File above the limit
- **WHEN** the file is larger than the limit of a state upload
- **THEN** the job says that the state is lost, with the size, the SHA-256 and the limit in bytes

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
- **THEN** the outcome is unknown, and a person can still store the file

#### Scenario: Automatic apply after a lost state
- **WHEN** a schedule or a merge starts an apply of that workspace
- **THEN** the server refuses it with a text that names the first job

#### Scenario: Launcher that reports nothing
- **WHEN** the server refused the last state upload of the job and the finish names no file
- **THEN** the hold stays

### Requirement: Release the workspace
The audited force-unlock SHALL end the hold, together with a lock of OpenTofu that is left. It
SHALL work when no lock is left. After a claim for a part of the state, only the release
of that claim SHALL end the hold.
Its rights and its fence do not change. The
kept file SHALL stay readable after it.

#### Scenario: Release with the HTTP backend
- **WHEN** OpenTofu released its own lock and a person with `unit:write-forced` runs the force-unlock
- **THEN** the hold ends, and the next apply starts

#### Scenario: Release with the cloud block
- **WHEN** the lock of the job is left and a person with `unit:write-forced` runs `tofu force-unlock`
- **THEN** the lock and the hold end in one transaction

#### Scenario: Missing right
- **WHEN** the caller has no `unit:write-forced`
- **THEN** the server answers 403 and writes a denied audit entry

### Requirement: Name a file that nobody stored
While a kept file is not stored, the workspace document, the alert and the lock information of the HTTP
backend SHALL name the job, the file and the command that stores it, or reads it when a store is not
possible. The answer of a force-unlock SHALL say that
the file was not stored, and its audit entry SHALL record this with the job and the SHA-256.

#### Scenario: Before the force-unlock
- **WHEN** a person reads the hold of the workspace, or OpenTofu with the HTTP backend does not get the lock
- **THEN** the text names the job and the command

#### Scenario: Force-unlock with a file that nobody stored
- **WHEN** a person runs the force-unlock and the file was not stored
- **THEN** the workspace is released, the answer names the file and the command that reads it, and the audit entry says that the file was not stored

#### Scenario: Force-unlock after a store
- **WHEN** a person stored the file before the force-unlock
- **THEN** the answer has no warning, and the audit entry names the stored version

### Requirement: Store the kept file
A person with `unit:write` and `unit:write-forced` SHALL be able to store the kept file as the
next version, one time, after the job ended and while its hold stands. The hold SHALL stay. The
server SHALL refuse the store for a job that had an apply claim for a part of the state. The store SHALL pass the gate and
the manual lock of a state write. The audit entry SHALL name the job, the version, the size and the
SHA-256.

#### Scenario: Store, then release
- **WHEN** a person stores the file and then runs the force-unlock
- **THEN** the current version has the resources of the file, and the next plan reads it

#### Scenario: Store after the release
- **WHEN** a person stores the file after the force-unlock
- **THEN** the server answers 409 and changes nothing, and the file stays readable

#### Scenario: Store before the end of the job
- **WHEN** a person stores the file while the job runs
- **THEN** the server answers 409 and changes nothing

#### Scenario: Lost answer
- **WHEN** the server has the last upload, only its answer was lost, and a person stores the file
- **THEN** the server writes no second version, and the file counts as stored

#### Scenario: Hold after a store
- **WHEN** a person stored the file and nobody released the workspace
- **THEN** an automatic apply does not start

#### Scenario: Missing right to store
- **WHEN** the caller has only one of the two rights, or uses a job token
- **THEN** the server answers 403 and writes a denied audit entry

#### Scenario: First apply
- **WHEN** the workspace has no state version and a person stores the file
- **THEN** the file is the first version

#### Scenario: Another lineage or base
- **WHEN** the lineage of the file or the base does not fit the current version
- **THEN** the server answers 409 and changes nothing

#### Scenario: Gate or manual lock
- **WHEN** a `state.write` gate refuses the operation `unlocked-write`, or the workspace has a manual lock
- **THEN** the server changes nothing and writes a denied audit entry

#### Scenario: Job with a claim of a part
- **WHEN** a person stores the file of a job that had an apply claim for a part of the state
- **THEN** the server answers 409, and the changes of the other jobs stay

### Requirement: Store a client-encrypted file
The server SHALL store a client-encrypted file as it is, only as the first version, or with the
lineage of the current version and a higher serial.

#### Scenario: Client-encrypted file
- **WHEN** the lineage is the one of the current version and the serial is higher
- **THEN** the server writes the bytes unchanged, and the next `tofu plan` with the key reads them

#### Scenario: Client-encrypted file that does not follow the current version
- **WHEN** the lineage or the serial does not fit
- **THEN** the server answers 409, and the guide says how to decrypt the file with OpenTofu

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
The server SHALL keep the file as long as the record of the job. This change SHALL NOT add a
removal of the file or of the job.

#### Scenario: File after the release
- **WHEN** a person released the workspace and did not store the file
- **THEN** the download still gives the file
