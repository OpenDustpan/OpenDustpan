## ADDED Requirements

### Requirement: A 401 says that a session ended by time

The server SHALL answer 401 with the code `session.ended-by-time` to a request with the cookie of a session that ended only because of its idle limit or its maximum length. The request SHALL authenticate nobody. For each other cause, the server SHALL answer the code `auth.unauthenticated` with one same body, also when the session is past its time too.

#### Scenario: Idle session
- **WHEN** a request comes with the cookie of a session that nobody used for the idle limit
- **THEN** the answer is 401 with the code `session.ended-by-time`

#### Scenario: Session at its maximum length
- **WHEN** a request comes with the cookie of a session that people used until its maximum length
- **THEN** the answer is 401 with the code `session.ended-by-time`

#### Scenario: Other cause and past the time
- **WHEN** a session ended by a sign-out, by the end of all sessions of the person or because the person is disabled, and it is past its time too
- **THEN** the answer is 401 with the code `auth.unauthenticated`

#### Scenario: Cookie that names no session
- **WHEN** a request has no cookie, a damaged cookie or the cookie of an unknown session
- **THEN** the body is the same as for each other cause with the code `auth.unauthenticated`
