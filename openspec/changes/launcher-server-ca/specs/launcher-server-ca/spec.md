## ADDED Requirements

### Requirement: Trust the named CA for the server only
With `--server-ca-file`, the launcher SHALL accept a certificate of the server that chains to a CA of
the file or to a root of the image. It SHALL use the CAs of the file for no other connection. No flag,
variable or setting SHALL turn the check of a certificate off.

#### Scenario: Server of a private CA
- **WHEN** the server has a certificate of the CA in the file
- **THEN** the launcher opens the session and runs the phase

#### Scenario: Server of another CA
- **WHEN** the certificate chains to no root of the image and to no CA of the file
- **THEN** the session exchange fails and no step starts

#### Scenario: Proxy with a certificate of the added CA
- **WHEN** an HTTPS proxy has a certificate that chains only to the CA of the file
- **THEN** the launcher refuses the connection to the proxy

#### Scenario: No flag
- **WHEN** the operator gives no `--server-ca-file`
- **THEN** the launcher accepts only the roots of the image

### Requirement: Check the CA file at the start
The launcher SHALL open the file one time, follow a link, and check the opened file before the session
exchange. It SHALL end with the exit code 64 when a check fails. It SHALL NOT continue with only the
roots of the image.

#### Scenario: ConfigMap mount
- **WHEN** the path is a link of a ConfigMap mount to a valid file
- **THEN** the launcher accepts the file

#### Scenario: Private key
- **WHEN** the file has a private key
- **THEN** the launcher ends with the exit code 64, and the error text has no content of the file

#### Scenario: Bad file
- **WHEN** the file is a pipe, a directory, above 64 KiB, empty, has more than 64 certificates, or has a certificate that is not a CA
- **THEN** the launcher ends with the exit code 64 and names the reason

#### Scenario: Read-only mount
- **WHEN** the user of the steps owns the file, and the mount of the file is read only
- **THEN** the launcher accepts the file

#### Scenario: Bundle with comments
- **WHEN** only lines that are empty or start with `#` are between valid CAs
- **THEN** the launcher accepts the file and uses each CA

#### Scenario: Damaged block
- **WHEN** the file has a damaged block, or other text outside the blocks, and also a valid CA
- **THEN** the launcher ends with the exit code 64

#### Scenario: File that a step can change
- **WHEN** the file or the target of the link is in the work directory or the secrets directory, or the group or others can write it
- **THEN** the launcher ends with the exit code 64

#### Scenario: File of the user of the steps
- **WHEN** the step user owns the file, or the launcher has no step user and its own user owns the file, and the mount is not read only
- **THEN** the launcher ends with the exit code 64

### Requirement: Show the added CAs
The log of the launcher and the job document SHALL name the subject, the end date and the SHA-256 of each added CA.
The server SHALL refuse values outside the limits of the contract.

#### Scenario: Job of a launcher with the flag
- **WHEN** a person reads the job
- **THEN** the phase names each added CA

#### Scenario: Hostile report
- **WHEN** a launcher sends a subject with a control character
- **THEN** the server answers 400 and writes a denied audit entry
