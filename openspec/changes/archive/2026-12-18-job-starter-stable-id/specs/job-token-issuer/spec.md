## ADDED Requirements

### Requirement: The starter of a job is named by its stable ID

The server SHALL store the stable ID of the principal record of the starter in the job when the job starts, and SHALL resolve the starter of the job by this ID only. The subject of the starter is a label.

#### Scenario: A principal made again with the subject gets no token
- **WHEN** an administrator deletes the starter of a job, someone makes a principal with the same subject, and a runner asks for the credentials of the job
- **THEN** the server answers 404, issues no token and writes an audit entry with the reason starter-gone

#### Scenario: A job with no starter ID gets no token
- **WHEN** a runner asks for the credentials of a job that stores no starter ID
- **THEN** the server answers 404, issues no token and writes an audit entry with the reason starter-gone

#### Scenario: A record of another principal gets no token
- **WHEN** the principal store answers with a record whose ID differs from the starter ID of the job
- **THEN** the server issues no token

#### Scenario: The token store refuses another starter
- **WHEN** a token is issued for a principal that is not the principal with the starter ID of the job
- **THEN** the store refuses the issue with ErrInvalid, and a read of a record of such a principal gives ErrNotFound

#### Scenario: The issue service refuses another starter ID
- **WHEN** a caller asks `jobtoken.Service.Issue` for a token with a starter ID that is empty or is not the starter ID of the job, also with the subject of the starter
- **THEN** the service refuses with `jobtoken.ErrInvalid` and the store writes nothing

#### Scenario: A stored job with a starter ID of another form is damaged
- **WHEN** the store reads a job body whose starter ID is not empty and does not have the form of a principal ID
- **THEN** the decode refuses the body with `ErrDamaged`
