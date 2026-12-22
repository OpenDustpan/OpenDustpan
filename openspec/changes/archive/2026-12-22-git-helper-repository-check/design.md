## Context

The launcher holds the git credential of a tool step in `helperServer`. The helper program `git-credential-dustpan` asks for it over the socket of the step. The process that writes to the socket is the step itself, so the launcher trusts no field of a request. The server does not trust the launcher.

## Decisions

1. **The server states the repository.** `GitCredential.repository` is the path of the git address that the server made, with no `.git`. The launcher does not derive it. A host whose addresses have a path before the repository works too. The server refuses an address whose path does not end with the repository of the code location.
2. **The launcher decides.** The helper program sends the path as git gave it. The launcher compares it, because the step can write to the socket itself.
3. **The path is checked and never changed.** `helper.RepositoryOf` accepts two or more parts of ASCII letters, digits, `.`, `_` and `-`, then an optional `.git` or `.git/info/lfs`, then an optional `/`. It refuses a percent sign, an empty part, `.`, `..`, a slash at the start and a repository of more than 1024 bytes. Git decodes percent-encoding before it asks a helper, so a valid address arrives with none.
4. **ASCII letter case does not count.** The Git hosts ignore it.
5. **A path that is not valid stays in the helper program.** The request then holds only `pathInvalid`. So a path of any length gives a refusal with a reason, and not a request line that is too long. `MaxHelperRequest` is 2 KiB, so that the longest host and the longest repository fit.
6. **No path is a refusal.** The reason is `git-no-path`, and the helper prints the command that sets `useHttpPath`.
7. **The refusals go in the end of the step.** No new route is necessary. At most 16 entries go in one end. A repeated request adds to the count of its entry. The last entry, `git-more-refusals`, counts the refusals with no entry of their own, so none is lost.
8. **The audit action is `source:fetch`.** It exists for the server that reads a repository. Here a step tried to read one. The constant moves to `internal/source`, and both packages use it.
9. **The entries pass the denial limiter.** The key is the session and the step. A launcher that repeats an end writes no more entries in the same minute. A failed append gives the write back, so the retry writes each entry. The appends do not use the context of the request, so a launcher that closes the connection cannot cause such a failure. A failure after some entries can write those entries twice. That is too many entries, and never too few.
10. **The record holds no token.** A repository that holds the token of the job or of git is recorded as `git-path-invalid` with no repository.

11. **One limit for a repository.** `protocol.MaxGitRepository` (1024 bytes) is the limit of the launcher, of the check of the server and of the entry. So the server never refuses an honest report for its length, and two long repositories never give equal entries.
12. **The mode of the pool is no condition for the report.** The server reads the pool at each request, and no record holds the mode that the step started with. An operator can change the mode from `forge` while a step runs. The launcher keeps the credential of the step and still reports its refusals. To refuse that report would fail the end of an honest step.

## Structure

`helper.RepositoryOf` is the one function that makes a repository from a path. The helper program and the launcher both call it. No type makes a wrong comparison impossible, because the path comes from another process as text. So `SameRepository` checks both values, and a removal test shows each check.

## Contract

### Runner protocol: `POST /runner/v1/session/credentials`

`git` gets the field `repository` (string), for example `"acme/infra"`.

### Runner protocol: `POST /runner/v1/session/steps/{step}/end`

The body gets the optional field `gitRefusals`:

```json
{"gitRefusals": [{"reason": "git-other-repository", "repository": "acme/other", "count": 3}]}
```

| Field | Rule |
| --- | --- |
| `reason` | `git-no-path`, `git-path-invalid`, `git-other-repository` or `git-more-refusals` |
| `repository` | A repository path. Present only for `git-other-repository` |
| `count` | 1 to 2147483647 |

204 when the entries are written. 400 `invalid` (`runner.ErrInvalid`) for a list of more than 16 entries, two entries with one reason and repository, or a field that breaks its rule. 503 `unavailable` (`namespace.ErrUnavailable`) when an entry cannot be written. The authorization of the route does not change: the proof of the session and its live claim.

### Audit entry

Action `source:fetch`, kind `security`, outcome `denied`, the session as the subject, the unit of the job as the object. Changes: `event` (`git-request-refused`), `step`, `reason`, `connection`, `count`, and `repository` and `suppressed` when they apply.

### Launcher: `pkg/launcher`, `pkg/launcher/helper`

```go
func ForgeGitConfig(host string) ([]byte, error) // ErrUnsafeGitHost

type Request struct {
	Kind        string `json:"kind"`
	Host        string `json:"host"`
	Path        string `json:"path,omitempty"`
	PathInvalid bool   `json:"pathInvalid,omitempty"`
}

type Answer struct {
	Token    string                    `json:"token,omitempty"`
	Username string                    `json:"username,omitempty"`
	Refused  protocol.GitRefusedReason `json:"refused,omitempty"`
}

func RepositoryOf(path string) (string, bool)
func ValidRepository(repo string) bool
func SameRepository(a, b string) bool
```

`helper.Run` returns `ErrRefused` for a refused git request. `TokenSource.GitToken` gets the path of the request.

## Layers (defense in depth)

| Layer | Check | Hostile test |
| --- | --- | --- |
| 1. Server, git address | https, no user, query or fragment, and a path that ends with the repository of the job | `TestGitCredential` |
| 2. Launcher, credential | A credential with no valid repository is dropped | `TestStepGitCredentialInvalid` |
| 3. Helper program, path | A path that is not valid is not sent | `TestGitHelperSendsThePath`, `TestRepositoryOf` |
| 4. Launcher, request line | A path only for git, never with the mark | `TestHelperServerPathOfARequest` |
| 5. Launcher, comparison | Only the repository of the credential gets the token | `TestHelperServerGitRepository` |
| 6. Helper program, answer | A refusal gives no credential, also with a token in the answer | `TestGitHelperRefused` |
| 7. Launcher, record | At most 16 entries, and no token in an entry | `TestHelperServerGitRefusalsAreBounded`, `TestHelperServerGitRepository` |
| 8. Server, step end | The allowlist of reasons, repositories and counts | `TestCheckGitRefusals`, `TestStepEndHostileGitRefusals` |
| 9. Server, entry | The job, namespace and unit of the claim, the limiter, and the cleaning of the text | `TestStepEndGitRefusalEntries`, `TestStepEndGitRefusalAuditFails`, `TestStepEndGitRefusalKeys`, `TestGitRefusalChangesHostileText` |
| 10. Git host | The token reads one repository (no change) | `TestGitCredential` |

## Threat model

- A step writes to the socket and skips the helper program: layers 4, 5 and 7.
- A step sends many requests: at most 16 entries for each step end.
- A step puts a token or a control character in the path: layers 3, 5 and 7. The record holds only the characters of a repository path.
- A hostile launcher reports false refusals: the server allows only valid values, and the entry names the session, the job and the unit of its own claim. A launcher that reports nothing hides its refusals. It holds the token already.

## Risks

- An image that uses the helper without `useHttpPath` gets no credential after this change. The message and the guide give the command.
- A path line of more than 64 KiB stops the helper program before it asks the launcher. Git gets no credential, and there is no entry.
- A launcher that stops before the end of the step loses the refusals of that step.

## Limits

- A request for another host, another port or another scheme gets no token and has no entry.
- A launcher of an older release ignores `git.repository`. It gives the token for each path on the host, and the Git host refuses another repository, because the token reads one repository only.
- A second end of a step in the same minute adds only to a count. The next entry of that step, or the next flush of the limiter, carries the count.
- Only the launcher screens a repository for the text of a token. The server does not know the token of git at the end of a step.
- The server accepts a report for a pool in each mode (decision 12).
