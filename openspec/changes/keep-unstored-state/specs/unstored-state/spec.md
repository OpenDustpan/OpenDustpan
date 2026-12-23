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
- **THEN** the finish says `lost`, and the lock stays held

### Requirement: Hold the workspace
After an apply or a destroy whose last state was not stored, the lock of the
workspace SHALL stay held. The workspace SHALL name the job and the reason. No other
apply SHALL start. The job SHALL keep its recorded result. The server SHALL send the
alert of an apply with no result.

#### Scenario: Automatic apply after a lost state
- **WHEN** a schedule or a merge starts an apply of that workspace
- **THEN** the server refuses it with a text that names the first job

#### Scenario: Launcher that reports nothing
- **WHEN** the server refused the last state upload of the job and the finish names no file
- **THEN** the lock stays held

### Requirement: Release with a choice
The force-unlock of a workspace with a kept file SHALL need `unit:write-forced`, a fresh
authentication and a choice, `store` or `refuse`. The choice `store` SHALL also need
`unit:write`. The audit entry SHALL name
the choice, the job, the size and the SHA-256.

#### Scenario: No choice
- **WHEN** a person runs `tofu force-unlock` on that workspace
- **THEN** the server answers 409 with the exact command of each choice, and releases nothing

#### Scenario: Missing right
- **WHEN** the caller has no `unit:write-forced`, or chooses `store` with no `unit:write`
- **THEN** the server answers 403 and writes a denied audit entry

### Requirement: Store the kept file
With `store`, the server SHALL write the file as the next
version with a new lineage and release the lock in one transaction. A client-encrypted
file SHALL be stored as it is, only with the lineage of the current version and a higher
serial.

#### Scenario: Store the file
- **WHEN** a person releases the lock with `store`
- **THEN** the next version has the resources of the file, and the next plan reads it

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
The download of the file SHALL need the actions of a full state read and a fresh
authentication. The server SHALL refuse a job token. Each download by a person SHALL write an audit
entry of the kind `reveal`. No log SHALL hold the content of the file.

#### Scenario: Job token
- **WHEN** a job token asks for the file, also the token of the same job
- **THEN** the server answers 403 and writes a denied audit entry

#### Scenario: Client-encrypted state
- **WHEN** OpenTofu encrypted the state on the client
- **THEN** the server stores and returns the encrypted bytes, and it never asks for a key

### Requirement: Retention of the kept file
The server SHALL keep the file as long as the job. While the lock of the workspace is
held because of that job, the retention SHALL NOT remove the file.

#### Scenario: Old job with a held lock
- **WHEN** the retention period of the job ended and the lock is still held because of it
- **THEN** the sweep keeps the job and the file
