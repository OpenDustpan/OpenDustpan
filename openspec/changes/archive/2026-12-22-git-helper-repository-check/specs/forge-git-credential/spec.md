## ADDED Requirements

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

## MODIFIED Requirements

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
