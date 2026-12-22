# Job token start-up read

## ADDED Requirements

### Requirement: Read of the user by a job token

The system MUST answer `GET /api/user` to a job token of a live job with the name of the job and the organization of the job only. A stored grant of the person who started the job MUST open that organization.

#### Scenario: Starter with two organizations

- **WHEN** the person who started the job can read two organizations, and the job token reads the user
- **THEN** the answer has the name of the job and the organization of the job, and no name, email address or other organization of that person

#### Scenario: The answer to the user read names its reasons

- **WHEN** a job token reads the user
- **THEN** the answer names the grant of the person who started the job and the item of the token limit

#### Scenario: Refused read of the user

- **WHEN** the job ended, or the person who started it has no grant in the namespace any more
- **THEN** the system refuses the read and writes a denied audit entry for a token that it still knows

### Requirement: Read of the default organization by a job token

The system MUST answer `GET /api/user/organizations/default` to a job token of a live job with the organization of the job only.

#### Scenario: Starter with another default organization

- **WHEN** the server gives the person who started the job another default organization, or none
- **THEN** the job token still gets the organization of its job

#### Scenario: The Pulumi CLI runs in a job

- **WHEN** the Pulumi CLI runs `preview` with the job token of a plan phase as its only credential
- **THEN** the command succeeds, and `up` fails until the job passes the apply decision
