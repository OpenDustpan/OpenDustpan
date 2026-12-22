## ADDED Requirements

### Requirement: The Pulumi CLI reads the config of its profiles
The server SHALL answer the list `environment:` of a stack with the merged `exports.pulumi` of the named profiles, in list order, with a mark on each secret. The caller MUST hold `profile:open` on each profile that the open reads.

#### Scenario: Config of a stack
- **WHEN** a developer lists a profile in `Pulumi.dev.yaml` and runs `pulumi up`
- **THEN** the program reads the config of the profile
- **AND** the state holds each secret as ciphertext

#### Scenario: Two profiles with one key
- **WHEN** two profiles of the list export the same key
- **THEN** the program gets the value of the later one

#### Scenario: Caller with no grant on an import
- **WHEN** the caller cannot open a profile that a listed profile imports
- **THEN** the answer is 403 and holds no name, path or value of that profile
- **AND** the audit log has an entry with the outcome denied

#### Scenario: Value marked never store
- **WHEN** a value of `exports.pulumi` is marked never store
- **THEN** the open and the check fail and name the path

### Requirement: A check shows no secret
The server SHALL answer `yaml/check` with no decryption, and with the text `[secret]` for each secret and for each text that an expression makes from a secret.

#### Scenario: Job token
- **WHEN** a job token calls `yaml/check`
- **THEN** the answer is 403 and the audit log has an entry with the outcome denied

#### Scenario: List the config
- **WHEN** a developer runs `pulumi config`
- **THEN** the output has each key and no secret value
- **AND** the server decrypts nothing

### Requirement: A refusal of a profile stops the CLI
The server SHALL answer a refused open with an error status and a message, and with no `diagnostics`, so that each command of the CLI exits with an error.

#### Scenario: Config with a refused profile
- **WHEN** a developer runs `pulumi config --open` and cannot open the profile
- **THEN** the CLI exits with 1 and prints the message

#### Scenario: Body with another key
- **WHEN** a request to `yaml/open` holds the key `values`
- **THEN** the answer is 400 with a diagnostic that says that OpenDustpan reads profiles in their own format

### Requirement: A job reads only the revisions that it fixed
The server SHALL open for a job token only a profile that an attachment of the job fixed, at the fixed revision, and SHALL answer no variables and no files.

#### Scenario: New revision during a job
- **WHEN** a person saves a new revision after the job started
- **THEN** the CLI in that job gets the config of the old revision
- **AND** the CLI in the next job gets the config of the new revision

#### Scenario: Tag of the attachment
- **WHEN** the list names the profile with the tag of its attachment, and the tag moved after the start
- **THEN** the CLI gets the fixed revision

#### Scenario: Another revision
- **WHEN** the list names a revision that the job did not fix
- **THEN** the open fails and names both revisions

#### Scenario: Profile that is not attached
- **WHEN** the list names a profile that the stack does not attach, or that does not exist
- **THEN** the open fails with the same text in both cases

### Requirement: Only the credential that opened a session reads it
The server SHALL give a session only to the principal or the job that made it, in the phase that made it, and SHALL check the grants or the authorities again at each read.

#### Scenario: Person who started the job
- **WHEN** the person who started a job reads the session of the job
- **THEN** the answer is 404

#### Scenario: Grant that ended
- **WHEN** the grant of the caller ended after the open
- **THEN** the read is denied and the server deletes the session

#### Scenario: Job that ended
- **WHEN** the job ended after the open
- **THEN** its token reads nothing
