## ADDED Requirements

### Requirement: A job ends only a lock that names its job

When a job token sends an unlock or a force-unlock of a workspace whose lock does not name the job of the token, the server SHALL refuse the request with 403 and keep the lock, whoever holds the lock and whatever actions the grant of the job has. An ordinary TFE-compatible unlock SHALL name the job or the safe name of the holder from `job-token-names-no-person` and say that a person ends the lock. A force-unlock SHALL retain the refusal of the job token rule before the server looks up a holder for the answer. The server SHALL write a denied audit entry. The handler of each API and the workspace service SHALL each refuse the request alone.

#### Scenario: The lock of another person
- **WHEN** a person holds the lock of a workspace, and a job of another person in its apply phase with `unit:write-forced` sends a force-unlock through the TFE-compatible API or an `UNLOCK` through the HTTP backend
- **THEN** the answer is 403 with the refusal of the forced action, the lock stays, and the audit log holds one denied entry

#### Scenario: The lock of another job
- **WHEN** job A holds the lock and the job token of job B sends an unlock or a force-unlock
- **THEN** the answer is 403, the lock stays, and the audit log holds one denied entry

#### Scenario: A lock that names no job
- **WHEN** the lock names no job, and a principal with the credential of a job token names no job either
- **THEN** the answer of an unlock and of a force-unlock is 403, and the lock stays

#### Scenario: The own lock of the job
- **WHEN** job A holds the lock and the job token of job A sends an unlock
- **THEN** the workspace is not locked

#### Scenario: A person ends the lock of a job
- **WHEN** job A holds the lock and a person with `unit:write-forced` sends a force-unlock with an access token
- **THEN** the workspace is not locked, and the audit log holds an entry of the kind `change` with the action `unit:write-forced`
