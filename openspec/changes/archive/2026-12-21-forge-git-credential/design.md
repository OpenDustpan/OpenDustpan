## Context

The launcher asks the server for the credentials of each tool step (`POST /runner/v1/session/credentials`), with the proof of its session key, while its claim is live. The helper server of the launcher answers the helper programs on a socket that only the step user reaches. This change adds the git credential to that path.

## Decisions

- The token is `forge.Tokens.RepoToken` for the repository of `job.Spec.Location`, of the connection of that location. The location must name the repository as a path of the connection, not as a URL.
- The host of the credential is the host of `forge.Tokens.GitURL` for that repository, with its port.
- The server makes the git token before the job token. A Git host that does not answer fails the request before any credential exists.
- A refusal gives no git credential and one denial entry. The job token is still made.
- The launcher keeps the credential only in the mode `forge` of its assignment. The answer of a server cannot turn the mode on.
- The helper compares the host of the request with the host of the credential, whole, with no regard to letter case. No suffix, no wildcard.
- The helper answers nothing after the expiry of the token.

## Structure

- The helper server holds the git credential in an unexported value that only `startHelper` sets. `answer` is the one function that reads it, and it reads it only after the host comparison.
- The server builds the answer from one function, `gitCredential`, whose result is a credential, a refusal with a reason code, or a failure. The caller cannot get a credential and a refusal together.
- A structure cannot remove the checks of the values of the Git host and of the forge adapter (the address, the scope, the expiry, the characters). Each is a guard with a removal test.
- No lint setting changes.

## Contract

### Runner protocol: `POST /runner/v1/session/credentials`

The answer gets one optional object. A server gives it only in the git credential mode `forge`, and only when no layer refuses.

```json
{
  "token": "<job token>",
  "expiresAt": "2026-12-18T12:30:00Z",
  "git": {
    "host": "github.com",
    "username": "x-access-token",
    "token": "<token of the Git host>",
    "expiresAt": "2026-12-18T13:00:00Z"
  }
}
```

`git.expiresAt` is RFC 3339 in UTC, at most 1 hour after the request. Status codes do not change: 200 with or without `git`; the existing 4xx answers; 5xx when the Git host does not answer, and then the answer holds no credential.

```go
// pkg/runner/protocol
type GitCredential struct {
	Host      string    `json:"host"`
	Username  string    `json:"username"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type CredentialsResponse struct {
	Token     string           `json:"token,omitempty"`
	ExpiresAt time.Time        `json:"expiresAt"`
	Files     []CredentialFile `json:"files,omitempty"`
	Git       *GitCredential   `json:"git,omitempty"`
}
```

### Server: `internal/api/runnerapi`

```go
// ForgeConnections opens the forge connection of a namespace; the Git host
// service implements it. Nil means this server gives no git credential.
type ForgeConnections interface {
	Open(ctx context.Context, e audit.Entry, ns namespace.Name, id string) (forge.Forge, error)
}
```

Audit entries use the action of the entry `credentials-issued` of the same request. The change `event` is `git-credential-issued` (with `step`, `host`, `repository`, `connection`, `expiresAt`) or `git-credential-refused` (outcome denied, with `step` and `reason`). No entry holds a token.

### Launcher helper: `pkg/launcher/helper`

```go
type Answer struct {
	Token    string `json:"token,omitempty"`
	Username string `json:"username,omitempty"` // of a git credential
}
```

The git helper program prints `username=<username>` and `password=<token>` for an answer with a token, and nothing for an answer with none.

## Layers (defense in depth)

The attacker controls the code of a step (it can send any request line to the helper socket and run git against any host), and the answers of a Git host. A second attacker controls a server answer to an older or misconfigured launcher.

| # | Layer | Where | Stops |
| --- | --- | --- | --- |
| 1 | The mode of the pool | server | a token for a pool in the mode `none` or `custom` |
| 2 | The code location of the job | server | a token with no job repository, or for a repository given as a URL |
| 3 | The open of the connection | server (`forge.Service.Open`) | a connection of another namespace, an installation that is not assigned |
| 4 | The capability `repo-token` | server | a long-lived token of a token connection: no call to `RepoToken` |
| 5 | The git address | server | a host from an address that is not https, or that has a user name |
| 6 | The token after the call | server | a token that is not scoped, has no expiry, has an expiry above 1 hour, or holds a control character |
| 7 | The audit entry before the answer | server | a token with no record |
| 8 | The mode of the assignment | launcher | a credential that a server sends outside the mode `forge` |
| 9 | The check of the credential | launcher | a host that is not a host name, an empty or expired token, a control character |
| 10 | The masks of the log | launcher | a token in the log of a step |
| 11 | The host comparison and the expiry | launcher helper server | a token for another host, another port, a sub-domain, or after the expiry |
| 12 | The characters of the answer | git helper program | a user name or a token that adds a line to the answer that git reads |

Each layer has a hostile test that sends the bad state straight to it, and a removal test. The tasks name them.

## Threat model

- A step asks the helper for a credential for a host that the attacker controls. Layer 11 answers nothing.
- A step uses the token against the Git host. The token reads one repository, the repository of the job, and ends after at most 1 hour (layers 2, 4 and 6). The step already has the code of that repository.
- A person sets a pool to `forge` to get the long-lived token of a token connection. Layers 4 and 6 refuse it.
- The token in text: the launcher masks it in the log of the step, and no audit entry, log line or error of the server holds it.

## Risks

- A step does not use the helper until a later change writes the git configuration of a step. This change makes the answer of the helper correct for that later change.
- The token reads the repository of the job only. A private module in another repository still needs the mode `custom`.
- A step that runs longer than 1 hour gets no credential after the expiry.
