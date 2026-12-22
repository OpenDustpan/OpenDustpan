# The git credential helper gives the token only for the repository of the job

Issue: #5453. The owner decided the rule in #2222 (item 2) on 2026-12-18: "option A, the job's repository only", and "a request for any other repository of the connection is refused with a denied audit entry".

## Why

A **runner operator** sets the git credential mode of a pool to `forge`. A tool step of a job then gets a token that reads the repository of the job only. A step that asks for another repository of the same host fails at the Git host, and no record says so. A **namespace administrator** who reads the audit log does not see that a step tried to read another repository.

The helper does not see the repository of a request:

- `git show origin/main:pkg/launcher/helper/helper.go` has the type `Request` with the fields `Kind` and `Host` only.
- `git grep -n 'useHttpPath' origin/main -- '*.go' docs/guides docs/reference` gives no line. Git sends the path of a request to a helper only with that setting.
- `git show origin/main:pkg/runner/protocol/protocol.go` has the type `GitCredential` with no repository.

The user path after this change:

1. The runner operator configures the image of the step with the two `git config` commands of the guide `docs/guides/runner-pools.md`.
2. A step reads the repository of the job. Git gets the token.
3. A step asks for another repository. Git gets no token, and the message of the helper says that the credential reads only the repository of the job.
4. The image does not set `useHttpPath`. Git gets no token, and the message of the helper gives the one command that helps.
5. The namespace administrator reads `GET /api/audit/entries`. It holds one denied entry for each refused repository of the step, with the job, the stack or workspace, the step, the reason and the repository.

## What Changes

1. **The runner protocol.** The git credential of a step names its repository. The end of a step carries the refused git requests, at most 16.
2. **The helper program** sends the path of the git request, or only a mark for a path that is not valid. It gives no credential for a refused request, and prints what to do.
3. **The launcher** compares the path with the repository of the credential, refuses each other request, and reports the refusals in the end of the step. `launcher.ForgeGitConfig` gives the git configuration of the mode `forge`, with `useHttpPath` for the host of the credential.
4. **The server** checks the reported refusals and writes one denied entry for each, with the job, the namespace and the unit of the claim.

### Not in this change

- The launcher does not yet write a git configuration into a step: `git grep -n 'GitConfig(' origin/main -- 'pkg/launcher/run/*.go'` gives no line. The image sets the two settings.
- A request for another host. It gets an answer with no credential and no entry, as before.

## Usability

The two commands of the guide configure an image. Each refusal has a message in the output of the step and an entry in the audit log, and the guide has a table with the action for each reason. What still costs the person time: the entries arrive at the end of the step and not at the time of the request, and an image that worked before with the mode `forge` must add `useHttpPath`.

## ADR check

Quotes are from `docs/adr/` on main at 8708b14. "Current rule" is from `docs/adr/INDEX.md`.

- **ADR 130, decision 11** (approved by the owner). "`forge`: the launcher is the git credential helper of the step. It answers a short-lived read-only token of the forge connection of the job, for the hosts of that connection only." Changed by ADR 164, 300 and 343, and none of them changes decision 11. The owner limited it to the repository of the job on 2026-12-18. No conflict.
- **ADR 134, decision 7.** It says that `launcher.GitConfig` gives the git configuration of a step. Changed by ADR 199, 330, 414 and 416 in decisions 2, 4, 5, 6, 9 and 11. `ForgeGitConfig` adds one setting for the mode `forge`. `GitConfig` does not change. No conflict.
- **ADR 135, decision 7** (owner). A tool that runs git during a step "gets the git credential mode of its pool". No change. No conflict.
- **ADR 250** (owner). "Fail closed and record: an unknown value, a parse error, missing configuration or a dependency error means deny. Every denial and every use of a privilege goes to the audit log." Changed by ADR 382 and 396. A request with no path or with a path that is not valid is refused and recorded. No conflict.
- **ADR 271, decision 3** (owner). The runner path refuses a token that is not scoped. No change. No conflict.
- **ADR 353, decision 6** (owner). "Security rules stay". The check has no setting that turns it off. No conflict.
- **ADR 382, decisions 1 to 3** (owner). A repeatable refusal goes through the shared denial limiter, and "No refusal leaves the count". The entries go through the limiter, with one key for each step of a session. Each entry has a count, and the last entry counts the refusals that have no entry of their own. No conflict.
- **ADR 73, 131 and 132.** The runner protocol can change before 1.0. A launcher that gets a credential with no repository gives no token.

`rg -l -i 'git credential|credential helper|useHttpPath' docs/adr` gives 0130, 0134, 0135, 0138, 0139 and 0271. ADR 138 and 139 have no rule for the path of a git request.

## Open questions

Open questions: none.

Questions that were considered, with the answer of each:

- Which repositories does a step read? The owner, 2026-12-18: the repository of the job only.
- A new route, or a field of the step end? A field of the step end. It has the session proof, the live claim, the fence, the check of the body and the retry, and the refusals of the helper socket use it already.
- What when the report fails? The step got no credential in any case. The server answers 503, and the launcher sends the end again. A launcher that stops before the end of the step loses the report, as it loses the refusals of the helper socket.
- Does the letter case count? No. GitHub, GitLab, Gitea and Forgejo ignore it. The token reads one repository, so the Git host is the second layer.
- Who sets `useHttpPath`? The configuration of the launcher, for the host of the credential only. Until the launcher writes it into a step, the image sets it.
- The adversarial second pass of `openspec/project.md` asks for a model of another provider. This session has none. The pull request body says so.
