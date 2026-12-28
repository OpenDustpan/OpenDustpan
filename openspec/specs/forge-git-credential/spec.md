# forge-git-credential Specification

## Purpose

A runner pool in `forge` mode can give a tool step read-only access to the
repository of its job. The Git helper supplies the token only for the exact
host and repository and only until the token expires. The audit log records each
refused request. The step image must configure Git to use the helper and to send
the path of the repository.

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

The launcher SHALL keep a git credential only if the assignment uses git credential mode `forge`, the host is a host name, the repository is a repository path, the user name and token are nonempty and free of control characters, and the token has not expired. It SHALL mask the token in logs before the helper starts. The helper SHALL supply the credential only before expiry and only for a git request whose full host matches the credential host and whose path names the repository of the credential, both regardless of case. All other git requests SHALL get an answer with no credential.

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

#### Scenario: The repository of the credential
- **WHEN** git asks for the host of the credential with the path `acme/infra`, `acme/infra.git`, `acme/infra.git/`, `acme/infra.git/info/lfs` or `ACME/Infra.git`, and the credential has the repository `acme/infra`
- **THEN** the helper answers the user name and the token

#### Scenario: A credential with no repository
- **WHEN** the server answer holds an object `git` with no repository, or with a repository that is not a repository path
- **THEN** the launcher drops the credential, and the helper answers no credential

### Requirement: The git credential names its repository

The object `git` of the credentials answer SHALL name the repository as the path of its git address, with no slash at the start and no `.git` at the end. The server SHALL refuse a git address that has a query or a fragment, or whose path is not a repository path that ends with the repository of the code location.

#### Scenario: A host with a path before the repository
- **WHEN** the git address of the repository `acme/infra` is `https://git.example.com/git/acme/infra.git`
- **THEN** the object `git` has the repository `git/acme/infra`

#### Scenario: The address of another repository
- **WHEN** the git address has the path of another repository
- **THEN** the answer holds no object `git`, and the audit log holds a denied entry with the reason `git-address-invalid`

### Requirement: The launcher refuses a git request for another repository

The launcher SHALL refuse a git request for the host of the credential when the path names another repository (`git-other-repository`), when there is no path (`git-no-path`), and when the path is not a repository path (`git-path-invalid`). It SHALL NOT change a path to make it valid. A refused request SHALL get no credential, also when the report of the refusal fails. The git helper program SHALL then end with an error that says what to do, and that holds no path.

#### Scenario: Another repository of the same host
- **WHEN** the credential has the repository `acme/infra` and git asks for `acme/other.git`
- **THEN** git gets no credential, and the launcher keeps a refusal with the reason `git-other-repository` and the repository `acme/other`

#### Scenario: No path
- **WHEN** git sends no path
- **THEN** git gets no credential, and the message of the helper gives the command that sets `credential.https://<host>.useHttpPath` to `true`

#### Scenario: A path that is not valid
- **WHEN** the path has a percent sign, an empty part, a part `.` or `..`, a slash at the start or a control character, or is longer than the limit
- **THEN** git gets no credential, and the launcher keeps a refusal with the reason `git-path-invalid` and no repository

#### Scenario: A token in the path
- **WHEN** the path holds the token of the job or of git
- **THEN** the refusal has the reason `git-path-invalid` and no repository

### Requirement: Each refused git request reaches the audit log with a bound

The step end SHALL carry `gitRefusals`: at most 16 entries with a reason, a repository for `git-other-repository` only, and a count. The last entry SHALL count each refusal that has no entry of its own, with the reason `git-more-refusals`. The server SHALL answer 400 and write no entry of a refused request for a list that breaks a rule. Otherwise it SHALL write one denied entry with the action `source:fetch` for each entry of the list, with the session, the job, the namespace and the unit of the claim. It SHALL limit the entries of a repeated step end.

#### Scenario: A step that asks for another repository
- **WHEN** a step end reports 3 requests for `acme/other`
- **THEN** the audit log holds one denied entry `source:fetch` with the job, the unit, the step, the reason `git-other-repository`, the repository `acme/other` and the count 3

#### Scenario: A step that asks for many repositories
- **WHEN** a step asks for 20 other repositories
- **THEN** the step end has 16 entries, and the last one has the reason `git-more-refusals` and the count 5

#### Scenario: A hostile report
- **WHEN** a step end reports an unknown reason, a repository with a line feed, a count of 0 or 17 entries
- **THEN** the server answers 400 and writes the entry `runner.step.end-refused` and no entry `source:fetch`

#### Scenario: The same step end again
- **WHEN** the launcher sends the same step end 3 times in one minute
- **THEN** the audit log holds the entries of one step end

#### Scenario: The audit log does not take the entry
- **WHEN** the append of an entry fails
- **THEN** the server answers 503, and the next step end writes the entries

### Requirement: The git configuration of the mode forge sends the path for one host

`launcher.ForgeGitConfig` SHALL return the configuration that uses only the git helper of the launcher and that sets `useHttpPath` for the host of the credential only. It SHALL return an error and no configuration for a host that is empty or has a character that a host does not have.

#### Scenario: A host with a line feed
- **WHEN** the host has a line feed, a quote, a space or a slash
- **THEN** the function returns an error and no configuration
