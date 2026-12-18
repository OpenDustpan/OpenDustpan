# launcher-helper-socket-part2 Specification

## Purpose

The launcher gives each step of the role tool its credentials: it asks the session for them, makes the credential files and the helper socket in the directory of the step with the step credential, masks the content of each file, and removes the directory at the end of the step. A step of another role gets none of this.

## Requirements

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

### Requirement: The per-step directory is removed with the socket

At the step end, the launcher SHALL close the listener and wait for each open connection. Then the removal of `launcher-step-user` SHALL remove `s-<index>` with the socket and the files. A failed removal SHALL give its sentinel `ErrStepDirRemove`, and no later step SHALL start.

#### Scenario: The removal fails

- **WHEN** the child cannot remove `s-<index>`
- **THEN** no later step starts, and the step end gives the one reason text of `launcher-step-user`

### Requirement: A hook step gets no helper socket

The launcher SHALL start the helper only for a step of the role `tool`. A step of another role SHALL get no `helper.sock`, no `profile` directory and no `DUSTPAN_HELPER_SOCKET`.

#### Scenario: A hook step finds no credential

- **WHEN** a hook step runs after a tool step
- **THEN** the hook step finds no `helper.sock`, no directory `profile` and no variable `DUSTPAN_HELPER_SOCKET`
