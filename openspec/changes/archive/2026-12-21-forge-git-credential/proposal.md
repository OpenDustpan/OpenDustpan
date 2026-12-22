# The git credential of the mode forge: a token for the repository of the job only

Issue: #2222 (item 2). The owner decided the open question of the change `git-source-fetcher` on 2026-12-18.

## Why

A **runner operator** sets the git credential mode of a pool to `forge`, so that a tool step can read a private repository with git, for example an OpenTofu module source. ADR 130 decision 11 says that the launcher is then the git credential helper of the step. Today the helper answers no credential to any git request:

- `git grep -n 'GitToken(' origin/main -- '*.go'` gives one line, the port: `pkg/launcher/credentials.go`. No type implements it.
- `git grep -n -A4 'func (s \*helperServer) answer' origin/main -- pkg/launcher/run/helpersrv.go` shows that each request that is not of the kind OpenTofu gets `{}`.
- `git grep -n 'GitCredential ' origin/main -- pkg/runner/protocol/protocol.go` gives no line: the credentials answer of the runner protocol has no git credential type.

So the mode `forge` fails closed, and issue #2222 item 2 has no helper answer on which the launcher can check the host.

The user path after this change: the runner operator sets `gitCredentials.mode` to `forge` on the pool (`PATCH` on the pool, see the guide (read only) `docs/guides/runner-pools.md`). A developer starts a job on a unit whose code location names a connection of the installation-level GitHub App. The launcher gets a token with the credentials of each tool step, and its helper answers the token to git for the host of the Git host only. When the connection is a token connection, the step gets no git credential, and the audit log of the namespace holds one entry with the reason `git-token-not-scoped`; the operator reads it with `GET /api/audit/entries`.

## What Changes

1. **The credentials answer of the runner protocol** gets the optional object `git`: the host, the user name, the token and its expiry.
2. **The server** makes the token when the pool of the job has the mode `forge`: a token of the forge connection of the code location of the job, for the repository of that location only, read-only, with an expiry of at most 1 hour. It refuses a token that is not scoped. It writes one audit entry for each token and for each refusal.
3. **The launcher** keeps the credential only when the assignment has the mode `forge`, adds the token to the masks of the log, and its helper answers it only to a git request for the exact host of the credential, and only before its expiry.

### Not in this change

- The launcher does not yet write a git configuration file or link the helper program `git-credential-dustpan` into a step. That part is missing for the OpenTofu helper too: `git grep -n 'GitConfig(' origin/main -- 'pkg/launcher/run/*.go'` gives no line. Until it lands, a step reaches the helper only when its image configures git to use it. A later change adds the configuration for both tools.
- A token for another repository of the connection. The owner decided: the repository of the job only.

## Depends on

The change `git-source-fetcher`: it adds `forge.Tokens.GitURL`, which gives the host of the credential.

## Usability

The runner operator sees the result in three places: the answer of the pool API shows the mode; the audit log shows each token (`git-credential-issued`, with the host, the repository and the expiry) and each refusal (`git-credential-refused`, with a reason code); a step with no credential runs, and git says that the authentication failed. The reason codes are `git-no-location`, `git-not-a-connection-repository`, `git-connection-refused`, `git-token-not-scoped`, `git-address-invalid` and `git-token-refused`. What still costs the person time: a step does not use the helper until the later change configures git.

## ADR check

Quotes are from `docs/adr/` on main at fd819b4. "Current rule" is from `docs/adr/INDEX.md`.

**ADR 130: Runner pools, runners and coordinators.** Changed by: ADR 164 (decision 5), ADR 300, ADR 343 (decision 3). Current rule: "this ADR, with ADR 164, 300, 343". None of them changes decision 11. The ADR says "The project owner approved every decision of this ADR".

- Decision 11: "`forge`: the launcher is the git credential helper of the step. It answers a short-lived read-only token of the forge connection of the job, for the hosts of that connection only." This change implements it. The decision does not say which repository the token reads. The owner decided on 2026-12-18: the repository of the code location of the job only. No conflict.
- Decision 11: "`none`: no git credential. This is the default." The server makes no token and calls no forge for a pool in the mode `none` or `custom`. No conflict.

**ADR 271: The Forge port, Git host connections and the installation-level GitHub App.** Status line: "Decisions 1 to 11 and 13 are owner". Changed by: ADR 286, 299, 300, 303, 336, 374; none changes decision 3 or the group `Tokens`.

- Decision 3 (owner): "The capability `repo-token` stays only for the git credential mode `forge` of a runner step (ADR 130 decision 11), for other live reads of a repository. The runner path refuses a token with `Scoped` not set, so a long-lived token never leaves the server." The server checks the capability before it asks for a token, and checks `Scoped` and the expiry of the token again after. No conflict.
- Decision 3 says "for other live reads of a repository", and RFC 89 gives "a private Git module source" as the example. With the owner's decision, the token reads the repository of the job, so a module in another repository is not readable with it. The owner's decision of 2026-12-18 is later than the RFC text and decides this point.

**ADR 135: The source pipeline.** Decision 7 (owner): "A tool that runs git during a step ... gets the git credential mode of its pool (ADR 130 decision 11): `none`, `forge` or `custom`. The mode `none` is the default." No conflict.

**ADR 131 and ADR 132: the runner protocol and its versions.** The object `git` is a new optional field of an answer. A launcher of an older release ignores it, and a server of an older release does not send it; both then give no git credential, as today. No conflict. The runner protocol is not a tool-compatible API, and it can change before 1.0 (ADR 73).

**ADR 250: Defense in depth for security code** (owner). The design lists each layer with its hostile test. Decision 3: "Every denial and every use of a privilege goes to the audit log." Each token and each refusal writes an entry.

**ADR 382: A repeatable domain refusal goes through the shared denial limiter.** A refusal of this change happens once for each tool step of a job, after the session checks. The existing refusal entries of the same request (`credentials-refused`) are written the same way. This change follows them.

rg used: `rg -l -i 'git credential|credential helper' docs/adr` gives 0130, 0134, 0135, 0139, 0271 and 0282. ADR 134 names the helper programs and the socket, which do not change. ADR 139 and 282 name the launcher dependencies, and this change adds none.

## Open questions

Open questions: none.

Questions that were considered, with the answer of each:

- Which repository does the token read? The owner, 2026-12-18: the repository of the code location of the job only.
- A new route, or a field of the credentials answer? A field: the launcher already asks for the credentials of each tool step, with the session proof and the live claim, and the token has the life of one step at most.
- What does a step get when the server refuses the git credential? The job token and no git credential, with a denial entry. The refusal of a git credential must not stop a step that needs no git.
- What when the Git host does not answer? The credentials request fails with an error that the launcher retries, and no job token is made, so the step does not start with a part of its credentials.
- A step that runs longer than the token lives? The token ends after at most 1 hour, and the helper answers nothing after the expiry. A later change can ask for a new token.
- Does the helper match a host by a suffix? No: the exact host with its port, with no regard to letter case.
- The adversarial second pass of `openspec/project.md` asks for a model of another provider. This session has none. The pull request body says so.
