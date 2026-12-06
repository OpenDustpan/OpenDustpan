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

The launcher SHALL refuse a credential file whose variable does not follow the fixed rule of the Q1 answer. The rule SHALL refuse at least `LD_PRELOAD`, `PATH`, each variable that starts with `DUSTPAN_`, the tool variables and the proxy and CA variables.

#### Scenario: A loader variable is refused

- **WHEN** the credentials answer holds a file with the variable `LD_PRELOAD`
- **THEN** the launcher does not start the step, and the step end reason names the variable

### Requirement: Limits of the credential files

The launcher SHALL refuse more than `MaxCredentialFiles` files, a file larger than `MaxCredentialFileBytes`, and more than `MaxCredentialBytes` in total.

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

#### Scenario: A slow client

- **WHEN** a client sends no newline within `HelperReadTimeout`
- **THEN** the launcher closes the connection

### Requirement: Start checks of the helper

Before the handoff, the launcher SHALL check that the longest possible socket path is at most 107 bytes, and end with `ExitUsage` if not. The launcher SHALL check that it can read the credentials of a socket peer, and end with `ExitSandbox` if not.

#### Scenario: A long secrets directory

- **WHEN** `--secrets-dir` makes the longest socket path 108 bytes or more
- **THEN** the launcher ends with `ExitUsage` and logs the length, the limit and the flag `--secrets-dir`
