## ADDED Requirements

### Requirement: Keep a state that was not stored
After a step that changes resources, the launcher SHALL look for a new file
`errored.tfstate` in the directory of the step, whatever the end of the step is. It
SHALL upload the file over the job session. The server SHALL seal the file and tie
it to the stable workspace, job, invocation, attempt, step and claim. The server SHALL NOT make a state version from
it without the action of a person.

#### Scenario: Refused last upload
- **WHEN** the server refuses the last state upload of an apply and OpenTofu ends with exit code 1
- **THEN** the job is failed, and it names the kept file with its size and SHA-256

#### Scenario: No file
- **WHEN** an apply finishes in time with a confirmed final save and the directory of the step has no `errored.tfstate`
- **THEN** the job names no kept file, and the hold ends with the result

#### Scenario: File of the source
- **WHEN** the source holds an `errored.tfstate` and the step does not change it
- **THEN** the launcher uploads nothing

#### Scenario: Lost claim
- **WHEN** the claim ended before the upload and the late window is open
- **THEN** the server takes the file from the session of that claim only
- **AND** the file is late evidence: a person can read it but cannot store it

#### Scenario: Link in place of the file
- **WHEN** `errored.tfstate` is a link, a pipe, a directory or a file of another user
- **THEN** the launcher does not read it, and the job says that the state is lost

#### Scenario: File after manual release
- **WHEN** a person released the workspace before the file arrives and the window is open
- **THEN** the server keeps the file as evidence and refuses a store with 409
- **AND** neither the hold nor the lease resumes

### Requirement: Authenticate the recovery file
The server SHALL verify the original session, signed digest and identity
at receipt. It SHALL serialize acceptance with finish, takeover and restore.
It SHALL record provenance and SHALL NOT renew the lease.

#### Scenario: Retry
- **WHEN** the same invocation and attempt repeat an upload within the window
- **THEN** identical bytes produce one encrypted file and the original 204 receipt, and different bytes give 409 `conflict`

#### Scenario: Wrong attempt or invocation
- **WHEN** the proof belongs to another attempt or invocation of the same job
- **THEN** the server refuses the file and audits the denial

#### Scenario: Closed window
- **WHEN** a finish, takeover, restore fence or the stored deadline precedes the upload
- **THEN** the server refuses the upload with 409 `window-closed` even if it is an identical retry

#### Scenario: Late file before release
- **WHEN** the server receives the file after lease loss but before the finish and deadline
- **THEN** a person can read it but cannot install it and the hold stays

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
The server SHALL create the hold with the changing step start in one transaction.
It SHALL keep the hold on lease loss, unknown end or missing or refused final state. The workspace SHALL name the job and the reason. The server SHALL
refuse each other apply. Only for a complete claim that the server derives, it SHALL refuse only an apply that
overlaps that claim. The job SHALL keep its recorded result. The server SHALL send the alert.

#### Scenario: OpenTofu releases its lock
- **WHEN** OpenTofu releases its lock, and the launcher did not upload the file yet
- **THEN** another run does not get the lock

#### Scenario: Disjoint apply
- **WHEN** the server derived a complete address set for the job, and another job has a claim that does not overlap it
- **THEN** the other job applies

#### Scenario: Restore an unresolved hold
- **WHEN** a backup contains a hold and its kept file and no later release exists for that hold
- **THEN** the restore preserves the hold and the kept file

#### Scenario: Restore after release
- **WHEN** the installation has a later recorded release for the hold in the backup
- **THEN** the release prevails and the restore does not reopen the hold

#### Scenario: Launcher dies after a timely upload
- **WHEN** the server received the file in time and no finish arrives before the deadline
- **THEN** the outcome is unknown
- **AND** a person can store the file only after the job ends, while the original whole-workspace hold remains active and all store checks pass

#### Scenario: Launcher dies after a late upload
- **WHEN** the server received the file in the late window and no finish arrives before the deadline
- **THEN** the outcome is unknown and the file remains evidence only
- **AND** the server refuses a store with 409 even if the original whole-workspace hold remains active

#### Scenario: Store and release race
- **WHEN** a store and a release run at the same time on one whole-workspace hold
- **THEN** they serialize in the store transaction
- **AND** a release that commits first makes the store answer 409, while a store that commits first writes the version and the release still ends the hold

#### Scenario: Automatic apply after a lost state
- **WHEN** a schedule or a merge starts an apply of that workspace
- **THEN** the server refuses it with a text that names the first job

#### Scenario: Launcher that reports nothing
- **WHEN** the server refused the last state upload of the job and the finish names no file
- **THEN** the hold stays

#### Scenario: No evidence of a final save
- **WHEN** the server has only an intermediate version and the signed finish says exit zero without a file
- **THEN** the hold survives the finish and a refresh and the recorded result stays

#### Scenario: Incomplete scope
- **WHEN** the only address set comes from the caller
- **THEN** the hold covers the whole workspace

#### Scenario: Restore an earlier backup
- **WHEN** a restore predates a live hold or its recorded release
- **THEN** the restore preserves the hold or release and fences the old writer

### Requirement: Release the workspace
After reconciliation the server SHALL require a person with `unit:write-forced`,
the exact affected jobs and a reason. It SHALL exclude competing writers,
audit success and denial and require a new lineage for whole-workspace release.

#### Scenario: Tool unlock
- **WHEN** the job releases its HTTP lock or a person tries a tool unlock without a reason
- **THEN** the hold stays and the CLI reports the tool lock separately

#### Scenario: Release after reconciliation
- **WHEN** the operator verifies real resources even without a file and meets all release conditions
- **THEN** the server releases the whole workspace with a new lineage and records the file disposition
- **AND** when no file exists, the release reason records the reconciliation; no store action exists

#### Scenario: Missing right
- **WHEN** the caller has only `unit:manage` or uses a job token
- **THEN** the server answers 403 and writes a denied audit entry

#### Scenario: Stale or unsafe release
- **WHEN** the job set changed, a competing writer exists or the server cannot fence the lineage
- **THEN** the server refuses release and audits the denial

### Requirement: Explain the recovery
The workspace, job and alert SHALL identify the hold and recovery action.
Authorized operators SHALL see the attempt, invocation, last durable version
and status of the file. The HTTP lock information SHALL name the next command.

#### Scenario: Missing state
- **WHEN** the final state is missing
- **THEN** the operator sees “Final state missing. Further writes are blocked.”
- **AND** the guide directs the operator to compare, reconcile and then release

### Requirement: Store the kept file
A person with `unit:write` and `unit:write-forced` SHALL be able to store a timely kept file as the
next version, one time, after the job ended and while its hold stands. The hold SHALL stay. The
server SHALL refuse the store for a job that had an apply claim for a part of the state. The store SHALL pass the gate and
the manual lock of a state write. The audit entry SHALL name the job, the version, the size and the
SHA-256.

#### Scenario: Store, then release
- **WHEN** a person stores the file and then releases the hold
- **THEN** the current version has the resources of the file, and the next plan reads it

#### Scenario: Store after the release
- **WHEN** a person stores the file after release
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
- **WHEN** the lineage of the file or the base does not fit the current version or the hold's recorded base version
- **THEN** the server answers 409 and changes nothing

#### Scenario: Gate or manual lock
- **WHEN** a `state.write` gate refuses the operation `unlocked-write`, or the workspace has a manual lock
- **THEN** the server changes nothing and writes a denied audit entry

#### Scenario: Job with a claim of a part
- **WHEN** a person stores the file of a job that had an apply claim for a part of the state
- **THEN** the server answers 409, and the changes of the other jobs stay

#### Scenario: Serial gap
- **WHEN** a person stores a valid timely file with serial 43 after serial 40 under a whole-workspace hold
- **THEN** the server preserves serial 43 and the exact bytes

### Requirement: Store a client-encrypted file
The server SHALL store a client-encrypted file as it is, only as the first version, or with the
lineage of the current version and a higher serial.

#### Scenario: Client-encrypted file
- **WHEN** the lineage is the one of the current version and the serial is higher
- **THEN** the server writes the bytes unchanged, and the next `tofu plan` with the key reads them

#### Scenario: Client-encrypted file that does not follow the current version
- **WHEN** the lineage or the serial does not fit
- **THEN** the server answers 409, and the guide explains local comparison without sharing the key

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
The server SHALL retain the encrypted original and its key through
reconciliation and state retention. It SHALL honor deletion holds and warn
before expiry.

#### Scenario: Expiry under a hold
- **WHEN** the job log expires or the state retention period ends during a hold
- **THEN** an authorized person can still download the original under reveal controls

#### Scenario: Expiry after reconciliation
- **WHEN** expiry approaches after reconciliation
- **THEN** the operator sees a warning before the file becomes eligible for deletion
