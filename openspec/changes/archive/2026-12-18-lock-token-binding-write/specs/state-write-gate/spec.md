## ADDED Requirements

### Requirement: A state write under a bound lock needs the token or the job that took it

When the lock of a workspace stores the access token or the job that took it, the server SHALL accept a state version create, a restore and a streamed state write of the holder subject only from that token or that job. Each other caller of the same subject SHALL get the lock conflict of its API, and the server SHALL write a denied `unit:write` audit entry. The handler and the workspace service SHALL each refuse the write alone.

#### Scenario: Another token of the same subject declares state
- **WHEN** token A of a person holds the lock and token B of the same person sends `POST /api/v2/workspaces/{id}/state-versions`
- **THEN** the answer is 409 with the code `workspace.locked` and the detail "is locked by User", no state version is declared, and the audit log holds a denied `unit:write` entry

#### Scenario: OpenTofu with another token of the same person
- **WHEN** token A holds the lock and OpenTofu with token B runs `tofu apply -lock=false`
- **THEN** OpenTofu fails with "Failed to save state" and "is locked by User", and the state does not change

#### Scenario: Another job of the same subject
- **WHEN** the job token of job A holds the lock and the job token of job B of the same subject declares state
- **THEN** the declare is refused with 409 and a denied `unit:write` entry

#### Scenario: A restore from another token
- **WHEN** token A holds the lock and token B of the same subject restores a state version
- **THEN** the answer is 409 with the code `workspace.locked` and no version is written

#### Scenario: A streamed write that names the lock of another token
- **WHEN** the lock that token A took through the TFE-compatible API holds the workspace and token B posts state to the HTTP backend with the ID of that lock
- **THEN** the answer is 423 with the lock info and no version is written

#### Scenario: A new lock after a force-unlock
- **WHEN** a principal with `unit:write-forced` force-unlocks the lock of token A and token B takes a new lock
- **THEN** token B declares state, and a declare of token A is refused with 409

### Requirement: A lock with no stored token keeps the subject rule

When the lock of a workspace stores no token and no job, the server SHALL apply the subject rule to a state write of the holder subject: the write meets the gates and the access limit of the token that writes.

#### Scenario: A lock that a session took
- **WHEN** a session or the bootstrap token took the lock and another token of the same subject declares state
- **THEN** the declare meets the gates and the access limit of that token, and no binding refusal applies
