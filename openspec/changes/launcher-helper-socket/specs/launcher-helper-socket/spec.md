## ADDED Requirements

### Requirement: The schema of exports.files in a profile

The profile save SHALL accept `exports.files` only as a map from a file name to an entry with the keys `variable` and `content`. A file name SHALL match `^[a-z0-9][a-z0-9._-]{0,62}$`. The `content` SHALL be one reference with the rules of a proxy secret field. Each variable SHALL be unique. The map SHALL hold at most `MaxCredentialFiles` entries. The save SHALL answer 400 for any other shape.

#### Scenario: A valid entry is saved

- **WHEN** a person saves a profile with the file `gcp-key.json`, the variable `GOOGLE_APPLICATION_CREDENTIALS` and a reference as `content`
- **THEN** the save succeeds and a read gives back the same entry

#### Scenario: A literal content is refused

- **WHEN** the `content` of an entry is a literal value, not a reference
- **THEN** the save answers 400 with an error that names the file

#### Scenario: An unknown key is refused

- **WHEN** an entry holds a key other than `variable` and `content`
- **THEN** the save answers 400 with an error that names the file and the key

### Requirement: The variable of a credential file is on a fixed allowlist

The profile save and the launcher SHALL each call `profile.CheckFileVariable`. It SHALL accept only these names: `AWS_SHARED_CREDENTIALS_FILE`, `AWS_WEB_IDENTITY_TOKEN_FILE`, `GOOGLE_APPLICATION_CREDENTIALS`, `KUBECONFIG`, `ARM_CLIENT_CERTIFICATE_PATH`, `ARM_CLIENT_ID_FILE_PATH`, `ARM_CLIENT_SECRET_FILE_PATH` and `ARM_OIDC_TOKEN_FILE_PATH`. It SHALL refuse each other name. The catalog of code rules SHALL record each name with its source.

#### Scenario: A loader variable is refused in the launcher

- **WHEN** the credentials answer holds a file with the variable `LD_PRELOAD`
- **THEN** the launcher does not start the step, and the step end reason names the variable

#### Scenario: A launcher variable is refused at the save

- **WHEN** a person saves a profile whose `exports.files` entry has the variable `DUSTPAN_HELPER_SOCKET`
- **THEN** the save answers 400 with an error that names the variable

#### Scenario: A name off the allowlist is refused

- **WHEN** the variable is `AWS_CONFIG_FILE`, `SSL_CERT_FILE` or `kubeconfig`
- **THEN** `profile.CheckFileVariable` returns an error that names the variable

#### Scenario: A name on the allowlist is accepted

- **WHEN** the variable is `GOOGLE_APPLICATION_CREDENTIALS`
- **THEN** the save and the launcher accept it

### Requirement: Helper-socket actions as the step user run in a child

With a step user, the launcher SHALL do each helper-socket action in its own `dustpan-step-child` child with the step credential. The actions are the operations `mkdir`, `write` and `bind` and the removal that `launcher-step-user` defines. The launcher SHALL call no `fchown` and SHALL need no `CAP_CHOWN`. A missing capability of the step user set SHALL end the launcher with `ExitSandbox` before the first child.

#### Scenario: The child makes the files and the socket

- **WHEN** the launcher prepares a tool step for the step user `3000:3000`
- **THEN** a child with the credential `3000:3000` makes `profile/`, each file and `helper.sock`, and each owner is `3000:3000` with no `fchown`

#### Scenario: The launcher has no CAP_CHOWN

- **WHEN** the launcher has only `CAP_SETUID` and `CAP_SETGID` for the step user `3000:3000`
- **THEN** the credential files and the socket are made, and the tool step reads them

#### Scenario: A capability is missing

- **WHEN** the launcher has the step user `3000:3000` and no `CAP_SETUID` in its effective set
- **THEN** the launcher ends with `ExitSandbox` with the reason `capability CAP_SETUID is missing from the effective set.`, and no child starts

#### Scenario: No step user

- **WHEN** the launcher has no step user
- **THEN** no child starts, and the launcher makes the files and the socket with the same checks

### Requirement: Credential files of a profile for a tool step

Before each step of the role `tool`, the launcher SHALL ask the session for the credentials of the step. A short-lived child with the step credential SHALL write each file in `profile` of the per-step directory, through `os.Root`, with mode 0600. The child SHALL check the mode and the owner with `fstat`. The launcher process SHALL make no credential file.

#### Scenario: A profile file reaches the tool step

- **WHEN** the credentials answer holds a file `key.json` with the variable `GOOGLE_APPLICATION_CREDENTIALS`
- **THEN** the tool step finds the file at `<per-step directory>/profile/key.json` with mode 0600 and the owner of the step user
- **AND** the variable `GOOGLE_APPLICATION_CREDENTIALS` holds that path

#### Scenario: A file made outside the child is refused

- **WHEN** a credential file has the owner of the launcher, not of the step user
- **THEN** the `fstat` check fails with `ErrStepOwner` and the step does not start

#### Scenario: A hostile file name is refused

- **WHEN** the credentials answer holds a file with the name `../launcher`
- **THEN** no file is written, the step does not start, and the step end reason names the file

#### Scenario: A link in the per-step directory is refused

- **WHEN** a link exists at the name of a credential file
- **THEN** no byte is written outside the per-step directory and the step does not start

### Requirement: The variable of each file holds its path, and the whole content is masked

The launcher SHALL set the variable of each credential file to the path of the file, never to its content. The launcher SHALL add the whole content of each file and the job token to the masks before the step starts. The launcher SHALL send each content to the child over a pipe, never in an argument or a variable.

#### Scenario: The content does not reach the log

- **WHEN** the tool step prints the whole content of a credential file
- **THEN** the step log shows the mask in place of the content

### Requirement: Limits of the credential files

The launcher SHALL refuse more than `MaxCredentialFiles` files, a file larger than `MaxCredentialFileBytes`, and more than `MaxCredentialBytes` in total.

#### Scenario: At the limit

- **WHEN** the answer holds 64 files of at most 16 KiB each
- **THEN** all 64 files are written

#### Scenario: Too many bytes

- **WHEN** the files of the answer hold more than `MaxCredentialBytes` in total
- **THEN** no file is written and the step does not start

### Requirement: Helper socket in the per-step directory for a tool step only

Only for a step of the role `tool`, the `bind` child SHALL bind `helper.sock` in `s-<index>`, which has mode 0700. The node SHALL get mode 0600 by `fchmodat`. The child SHALL send the listener over its standard output with `SCM_RIGHTS`. `EADDRINUSE` SHALL fail the step with no unlink and no retry. The launcher SHALL set `DUSTPAN_HELPER_SOCKET` only for a tool step.

#### Scenario: A hook step finds no credential

- **WHEN** a hook step runs after a tool step
- **THEN** the hook step finds no `helper.sock`, no directory `profile` and no variable `DUSTPAN_HELPER_SOCKET`

#### Scenario: A third user cannot reach the socket

- **WHEN** a process of a third user ID opens the socket path or a file path
- **THEN** the open fails with `EACCES`

#### Scenario: A node exists at the socket name

- **WHEN** a node exists at `helper.sock` and the bind gives `EADDRINUSE`
- **THEN** the step fails before its start, and the node is not unlinked

### Requirement: The launcher checks the received listener

Before it uses the descriptor from the `bind` child, the launcher SHALL check that `SO_DOMAIN` is `AF_UNIX`, `SO_TYPE` is `SOCK_STREAM` and `SO_ACCEPTCONN` is 1. It SHALL check that `getsockname` gives the expected socket path. Any other value SHALL end the launcher with `ExitSandbox`.

#### Scenario: A listener on another path

- **WHEN** the child sends a listening Unix socket whose address is not the expected path
- **THEN** the launcher does not accept on it and ends with `ExitSandbox`

### Requirement: The per-step directory is removed with the socket

At the step end, the launcher SHALL close the listener and wait for each open connection. Then the removal of `launcher-step-user` SHALL remove `s-<index>` with the socket and the files. A failed removal SHALL give its sentinel `ErrStepDirRemove`, and no later step SHALL start.

#### Scenario: The removal fails

- **WHEN** the child cannot remove `s-<index>`
- **THEN** no later step starts, and the step end gives the one reason text of `launcher-step-user`

### Requirement: The peer of each connection is the step user

On each connection, before it reads a byte, the launcher SHALL read the user ID of the peer from the credentials of the socket. The launcher SHALL answer only when that user ID is the user ID of the step user. Otherwise the launcher SHALL close the connection with no bytes and count a denial with the reason `peer`. A failed read of the credentials SHALL count a denial with the reason `peercred`.

#### Scenario: Another user asks the socket

- **WHEN** a process of another user ID connects to the helper socket and sends a valid request
- **THEN** the launcher closes the connection with no answer
- **AND** the launcher counts one denial with the reason `peer`

#### Scenario: The step user asks for the server host

- **WHEN** a process of the step user asks for kind `opentofu` and the host of the server
- **THEN** the launcher answers the job token in one JSON line

#### Scenario: The step user asks for another host

- **WHEN** a process of the step user asks for kind `opentofu` and another host
- **THEN** the launcher answers `{}`

### Requirement: Each helper request is checked at the boundary

The launcher SHALL read one request line of at most `MaxHelperRequest` bytes, across any number of writes. It SHALL refuse an unknown field, a kind other than `opentofu` and `git`, and a host that `helper.ValidHost` refuses. A refused request SHALL close the connection with no bytes and count a denial with the reason `request`.

#### Scenario: An unknown kind

- **WHEN** the step user sends a request with the kind `ssh`
- **THEN** the launcher closes the connection with no answer and counts one denial with the reason `request`

#### Scenario: A request line in three writes

- **WHEN** the step user sends a valid request line in three writes
- **THEN** the launcher answers the request

### Requirement: Connection and time limits of the helper

The launcher SHALL hold at most `MaxHelperConns` connections. It SHALL close a connection above the limit with no bytes and count a denial with the reason `limit`. It SHALL close a connection with no full line within `HelperReadTimeout` and count a denial with the reason `deadline`.

#### Scenario: Connection 17

- **WHEN** 16 connections are open and a seventeenth connects
- **THEN** the launcher closes the seventeenth with no bytes and counts one denial with the reason `limit`

#### Scenario: A slow client

- **WHEN** a client sends no newline within `HelperReadTimeout`
- **THEN** the launcher closes the connection and counts one denial with the reason `deadline`

### Requirement: Socket denials reach the audit log with one count for each reason

The step end SHALL carry `helperDenials`: one entry for each reason with a count above 0. A reason SHALL be one of `peer`, `peercred`, `request`, `limit` and `deadline`. The server SHALL answer 400 and write `runner.step.end-refused` for an unknown reason, a reason twice, more than 5 entries, or a count out of range. Otherwise it SHALL write one `runner.helper.denied` entry that names each reason and its count.

#### Scenario: Denials of two reasons in one step

- **WHEN** the step end carries `peer` with the count 2 and `limit` with the count 1
- **THEN** the server writes one audit entry `runner.helper.denied` with outcome denied that names `peer` 2 and `limit` 1

#### Scenario: An unknown reason

- **WHEN** the step end carries the reason `other`
- **THEN** the server answers 400 and writes the audit entry `runner.step.end-refused`

#### Scenario: No denials

- **WHEN** the step end carries no `helperDenials`
- **THEN** the server writes no audit entry `runner.helper.denied`

#### Scenario: The audit store fails

- **WHEN** the append of `runner.helper.denied` fails
- **THEN** the server answers 503, not 204, and the launcher sends the step end again

### Requirement: Start checks of the helper

Before the handoff, the launcher SHALL compute the longest socket path: the length of `--secrets-dir` plus 46 bytes. It SHALL end with `ExitUsage` when the sum is above 107 bytes, or when `--secrets-dir` holds a `:`. The launcher SHALL check that it can read the credentials of a socket peer, and end with `ExitSandbox` if not.

#### Scenario: A long secrets directory

- **WHEN** `--secrets-dir` has 62 bytes, so the longest socket path has 108 bytes
- **THEN** the launcher ends with `ExitUsage` and logs the length, the limit and the flag `--secrets-dir`

#### Scenario: A colon in the secrets directory

- **WHEN** `--secrets-dir` holds a `:`
- **THEN** the launcher ends with `ExitUsage`, because `:` separates the paths of `KUBECONFIG`
