## ADDED Requirements

### Requirement: Credential files of a profile for a tool step

Before each step of the role `tool`, the launcher SHALL ask the session for the credentials of the step. The launcher SHALL write each credential file in the directory `profile` of the step through `os.Root`, with mode 0600. The launcher SHALL set the owner of each file to the step user before it writes the first byte. It SHALL check the mode and the owner with `fstat`.

#### Scenario: A profile file reaches the tool step

- **WHEN** the credentials answer holds a file `key.json` with the variable `GOOGLE_APPLICATION_CREDENTIALS`
- **THEN** the tool step finds the file at `<step directory>/profile/key.json` with mode 0600 and the owner of the step user
- **AND** the variable `GOOGLE_APPLICATION_CREDENTIALS` holds that path

#### Scenario: A hostile file name is refused

- **WHEN** the credentials answer holds a file with the name `../launcher`
- **THEN** the launcher writes no file, does not start the step, and gives the step end a reason that names the file

#### Scenario: A link in the step directory is refused

- **WHEN** a link exists at the name of a credential file
- **THEN** the launcher writes no byte outside the step directory and does not start the step

### Requirement: The variable of each file holds its path, and the content is masked

The launcher SHALL set the variable of each credential file to the path of the file, never to its content. The launcher SHALL add each file content and the job token to the masks before the step starts.

#### Scenario: The content does not reach the log

- **WHEN** the tool step prints the content of a credential file
- **THEN** the step log shows the mask in place of the content

### Requirement: The variable of a credential file follows a fixed rule

The profile save and the launcher SHALL each call `profile.CheckFileVariable`. It SHALL accept only a name that matches `^[A-Z][A-Z0-9_]{0,63}$` and is not on the denylist. The denylist SHALL be fixed in code and recorded in the catalog of code rules. The pattern refuses the lower-case names `https_proxy`, `http_proxy` and `no_proxy`.

#### Scenario: A loader variable is refused

- **WHEN** the credentials answer holds a file with the variable `LD_PRELOAD`
- **THEN** the launcher does not start the step, and the step end reason names the variable

#### Scenario: A profile with a denied variable is not saved

- **WHEN** a person saves a profile whose `exports.files` entry has the variable `DUSTPAN_HELPER_SOCKET`
- **THEN** the save is refused with an error that names the variable

#### Scenario: A cloud key variable is accepted

- **WHEN** the variable is `GOOGLE_APPLICATION_CREDENTIALS`
- **THEN** the save and the launcher accept it

### Requirement: The prefix rules of the variable denylist

`profile.CheckFileVariable` SHALL refuse each name that starts with `DUSTPAN_` or `LD_`. The prefix `DUSTPAN_` covers `DUSTPAN_JOB_ID`, `DUSTPAN_PHASE`, `DUSTPAN_STEP`, `DUSTPAN_UNIT`, `DUSTPAN_NAMESPACE`, `DUSTPAN_COMMIT`, `DUSTPAN_SERVER_URL`, `DUSTPAN_SWEEP_REPORT` and `DUSTPAN_HELPER_SOCKET`. The prefix `LD_` covers `LD_PRELOAD`, `LD_LIBRARY_PATH` and `LD_AUDIT`.

#### Scenario: A launcher variable is refused

- **WHEN** the variable is `DUSTPAN_SERVER_URL`
- **THEN** `profile.CheckFileVariable` returns an error that names the variable

### Requirement: The exact names of the variable denylist

`profile.CheckFileVariable` SHALL refuse each of these exact names: `PATH`, `HOME`, `TMPDIR`, `LANG`, `TF_CLI_CONFIG_FILE`, `PULUMI_HOME`, `PULUMI_BACKEND_URL`, `GIT_CONFIG_GLOBAL`, `SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`, `REQUESTS_CA_BUNDLE`, `AWS_CA_BUNDLE`, `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY`.

#### Scenario: A CA variable is refused

- **WHEN** the variable is `SSL_CERT_FILE`
- **THEN** `profile.CheckFileVariable` returns an error that names the variable

### Requirement: Limits of the credential files

The launcher SHALL refuse more than `MaxCredentialFiles` files, a file larger than `MaxCredentialFileBytes`, and more than `MaxCredentialBytes` in total.

#### Scenario: At the limit

- **WHEN** the answer holds 64 files of at most 16 KiB each
- **THEN** the launcher writes all 64 files

#### Scenario: Too many bytes

- **WHEN** the files of the answer hold more than `MaxCredentialBytes` in total
- **THEN** the launcher writes no file and does not start the step

### Requirement: Helper socket for a tool step only

The launcher SHALL listen on `<step directory>/helper.sock` only during a step of the role `tool`. The socket SHALL have mode 0600 and the owner of the step user. The launcher SHALL set `DUSTPAN_HELPER_SOCKET` only for a tool step. At the step end, the launcher SHALL close the socket, wait for each open connection, and remove the step directory.

#### Scenario: A hook step finds no credential

- **WHEN** a hook step runs after a tool step
- **THEN** the hook step finds no `helper.sock`, no directory `profile` and no variable `DUSTPAN_HELPER_SOCKET`

### Requirement: The peer of each connection is the step user

On each connection, before it reads a byte, the launcher SHALL read the user ID of the peer from the credentials of the socket. The launcher SHALL answer only when that user ID is the user ID of `StepUser.Owner` for the launcher. Otherwise, or when the read of the credentials fails, the launcher SHALL close the connection with no bytes and record a denial.

#### Scenario: Another user asks the socket

- **WHEN** a process of another user ID connects to the helper socket and sends a valid request
- **THEN** the launcher closes the connection with no answer
- **AND** the launcher records one denial with the reason `peer`

#### Scenario: The step user asks for the server host

- **WHEN** a process of the step user asks for kind `opentofu` and the host of the server
- **THEN** the launcher answers the job token in one JSON line

#### Scenario: The step user asks for another host

- **WHEN** a process of the step user asks for kind `opentofu` and another host
- **THEN** the launcher answers `{}`

### Requirement: Each helper request is checked at the boundary

The launcher SHALL read one request line of at most `MaxHelperRequest` bytes within `HelperReadTimeout`. It SHALL refuse an unknown field, a kind other than `opentofu` and `git`, and a host that `helper.ValidHost` refuses. It SHALL hold at most `MaxHelperConns` connections. A refused request SHALL close the connection with no bytes and record a denial.

#### Scenario: An unknown kind

- **WHEN** the step user sends a request with the kind `ssh`
- **THEN** the launcher closes the connection with no answer and records one denial

#### Scenario: Connection 17

- **WHEN** 16 connections are open and a seventeenth connects
- **THEN** the launcher closes the seventeenth with no bytes

#### Scenario: A slow client

- **WHEN** a client sends no newline within `HelperReadTimeout`
- **THEN** the launcher closes the connection

### Requirement: Socket denials reach the audit log

The step end SHALL carry the count of socket denials and the first reason. The server SHALL write one audit entry `runner.helper.denied` for each step with a count above 0.

#### Scenario: Three denials in one step

- **WHEN** the launcher refuses three connections in one step
- **THEN** the step end carries the count 3 and the first reason
- **AND** the server writes one audit entry `runner.helper.denied` with outcome denied

### Requirement: Order of the owners

The launcher SHALL set the owner of each credential file before its first byte. It SHALL give the step directory to the step user last, after the files and the socket exist.

#### Scenario: No credential before the owner

- **WHEN** the launcher writes a credential file
- **THEN** the file already has the owner of the step user

### Requirement: Start checks of the helper

Before the handoff, the launcher SHALL check that the longest possible socket path is at most 107 bytes, and end with `ExitUsage` if not. The launcher SHALL check that it can read the credentials of a socket peer, and end with `ExitSandbox` if not.

#### Scenario: A long secrets directory

- **WHEN** `--secrets-dir` makes the longest socket path 108 bytes or more
- **THEN** the launcher ends with `ExitUsage` and logs the length, the limit and the flag `--secrets-dir`
