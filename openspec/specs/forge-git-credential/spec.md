# forge-git-credential Specification

## Purpose

A runner pool in `forge` mode can give a tool step read-only access to the
repository of its job. The Git helper supplies the token only for the exact
host and only until the token expires. The step image must configure Git to
use the helper.

## Requirements

### Requirement: The server makes a git credential only for the repository of the job, in the mode forge

For a tool step credentials request, the server SHALL make a git credential only if the job pool uses git credential mode `forge` and the job code location names a forge connection repository by path. The credential SHALL use that repository's git host and a read-only token from that connection for that repository alone, valid for at most 1 hour. The server SHALL refuse an unscoped token and SHALL NOT request a token from a connection without the `repo-token` capability.

#### Scenario: A pool in the mode forge
- **WHEN** the launcher asks for the credentials of a tool step of a job whose pool has the mode `forge` and whose code location names a repository of an app connection
- **THEN** the answer holds the job token and the object `git` with the host of the Git host, a user name, a token and an expiry of at most 1 hour

#### Scenario: A pool in the mode none
- **WHEN** the pool has the mode `none` or `custom`
- **THEN** the answer holds no object `git`, and the server calls no forge

#### Scenario: A token connection
- **WHEN** the connection of the code location has no capability `repo-token`
- **THEN** the answer holds the job token and no object `git`, the server does not ask the connection for a token, and the audit log holds a denied entry with the reason `git-token-not-scoped`

#### Scenario: A code location with a URL
- **WHEN** the repository of the code location is a URL
- **THEN** the answer holds no object `git`, and the audit log holds a denied entry with the reason `git-not-a-connection-repository`

#### Scenario: A token with a long life
- **WHEN** the forge adapter answers a token that expires in 2 hours, or a token with no expiry
- **THEN** the answer holds no object `git`, and the audit log holds a denied entry with the reason `git-token-not-scoped`

#### Scenario: A Git host that does not answer
- **WHEN** the forge adapter answers that the Git host is not available
- **THEN** the request fails with a server error, and the server makes no job token

### Requirement: Each git credential and each refusal has an audit entry with no token

The server SHALL write one audit entry for each git credential that it gives, with the event `git-credential-issued`, the step, the host, the repository, the connection and the expiry, and one entry with the outcome denied and a reason code for each refusal. It SHALL NOT give a credential when it cannot write the entry. No entry, log line or error SHALL hold the token.

#### Scenario: The audit log does not answer
- **WHEN** the server cannot write the entry of a git credential
- **THEN** the request fails, and the answer holds no credential

#### Scenario: The token in text
- **WHEN** the server gives a git credential
- **THEN** the token is only in the field `git.token` of the answer

### Requirement: The launcher answers the git credential only for its host, in the mode forge, before its expiry

The launcher SHALL keep a git credential only if the assignment uses git credential mode `forge`, the host is a host name, the user name and token are nonempty and free of control characters, and the token has not expired. It SHALL mask the token in logs before the helper starts. The helper SHALL supply the credential only before expiry and only for a git request whose full host matches the credential host regardless of case. All other git requests SHALL get an answer with no credential.

#### Scenario: The host of the credential
- **WHEN** git asks the helper for `github.com` and the credential has the host `github.com`
- **THEN** the helper answers the user name and the token

#### Scenario: Another host
- **WHEN** git asks for `evil.example`, `github.com:8443`, `api.github.com` or `github.com.evil.example`
- **THEN** the helper answers no credential

#### Scenario: A credential outside the mode forge
- **WHEN** the assignment has the mode `none` and the server answer holds an object `git`
- **THEN** the launcher drops the credential, and the helper answers no credential

#### Scenario: After the expiry
- **WHEN** git asks for the host of the credential after the expiry of the token
- **THEN** the helper answers no credential

#### Scenario: A user name with a line feed
- **WHEN** the answer of the helper server holds a user name with a line feed
- **THEN** the git helper program prints nothing and ends with a usage error
