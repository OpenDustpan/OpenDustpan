## Context

Write-back is the executor that commits API config edits to the git host. It runs in the server on the durable runner, uses the Forge port, and the team CI applies the change.

## Decisions

1. **A review request is the default.** The delivery comes from the effective unit settings (`writeBack.delivery`). The built-in value is `review-request`: the executor commits to the new branch `dustpan/<job ID>` and opens a review request into the branch of the code location. `direct-push` is an option: the executor commits to the branch of the code location. The start request has no field for the delivery. A start request with edits cannot name a location or a pool either: both come from the unit settings, so a caller cannot send the push to a different branch, repository or connection. The job fixes the delivery at start.
2. **The server fixes the base commit at start.** The planner reads the head of the branch of the code location and stores it as `Location.Revision`. The deliver phase reads each file at that commit, changes only the keys of the edits, and creates a missing editable file. So each run of the phase makes the same bytes, and the digest in the proof of the commit is the same for each try. The start makes the edit one time on the files at the base commit and throws the result away. An edit that cannot work, or that names a secret, is refused before the server stores it.
3. **A key that changed fails the job.** Before the commit, the executor reads the head of the branch. When the head is not the base, it reads the files again and compares the edited keys. A changed key fails the job, and the reason names the file and the key and no value. For a direct push, the adapter also refuses a branch that moved when the move touched a file of the commit (ADR 336 decision 4). The two checks do not rely on each other.
4. **One commit for each job.** On each claim for which `job.NeedsCommitLookup` is true, and after each failed commit call, the executor calls `Commits.FindCommit` on the branch that it commits to. It records a commit that it finds and makes no second one. For a review request, the executor first reads the review request of the branch in every state (NEW port method `Reviews.FindReview`), because a person can merge or close it, and the host can delete the branch, before a takeover. A review request that the connection opened and that is merged or closed is final: the executor records the delivery and then the merge or the close, and makes no second commit. The time for `FindCommit` starts 10 minutes before the job, so that a clock difference does not hide the commit.
5. **An untrusted commit stops the job.** On `forge.ErrUntrustedCommit`, the executor writes one `security` audit entry with the job, the repository and the failed check, and with no text from the host. It fails the job with a fixed reason and does not retry. A new version of the server that writes different bytes for the same edit also ends here. Golden files of the editors make such a change visible in review.
6. **The editors change bytes, not documents.** An editor finds the bytes of the value of one top-level key and replaces only them. Order, comments and formatting of the rest stay. After the change it parses both documents and checks that only the named keys differ. A file that it cannot edit this way (a duplicate key, an anchor, a flow map) is refused.
   - OpenTofu: `*.tfvars.json`. A key is the name of a variable.
   - Pulumi: `Pulumi.<stack>.yaml`. A key is a name in `config`, for example `app:size`. The editor refuses a value that has the key `secure` at any level, in the file or in the edit. An edit in plain text would put a secret in git.
7. **The merge and the close come from the host.** A verified pull request event names a review request. The server reads it with `ReadReview` and never decides on the event alone. A merge applies `merged` with the merge time of the host, when the review request is from the branch of the job in the same repository, its target is the branch of the code location, and the files at the merge commit have the values of the edits. Each other merge, and a close with no merge, applies `rejected` with a fixed reason. The values decide and not the commit, because a squash or a rebase makes a new commit.
8. **No merge is lost.** The server reads the review request one time after it records the delivery, because a merge can arrive first. The transaction that stores the receipt of an event starts a durable operation, so a read that fails tries again. A cancel and an expiry read the review request before they end the job. One catch-up read at the start of the server covers a lost event (ADR 299 decisions 29 and 30). A connection with a token gets no events, so it has only these reads.
9. **A failed job leaves no branch.** When the deliver phase fails or is canceled after the commit to `dustpan/<job ID>`, the job store starts `job.abandon`. It closes the review request and deletes the branch, and it finds both by the name of the branch. It never deletes a different branch. A direct push stays: a push cannot be undone.
10. **The files bind to the unit.** An edit must pass three checks: the path is in the effective `writeBack.files`, with the default file of the tool when the settings name none; its format is known; and for a Pulumi stack the file is the settings file of this stack. So a writer of the stack `dev` cannot edit `Pulumi.prod.yaml`.
11. **Nobody approves an edit blind.** A review request shows the values in git. A direct push shows them nowhere before the commit. So `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}/edits` returns the file, the key, the old value at the base commit and the new value. It needs the right to approve or to start that job, and each read writes an audit entry with no value. An approval belongs to one phase of one job, and no method of the job store changes the specification of a stored job. The base commit is fixed too. So the approval covers exactly what the approver read, and no hash is necessary. A conformance test applies each event and checks that the edits stay the same.
12. **The address of the person.** The `Co-authored-by` line uses the first address that exists: the no-reply address of the linked GitHub account, which hides the private address, then an email address that the sign-in verified. An address that is not verified could name another person, so it never goes into a commit. With no address, the message gives the display name and has no such line. A name with a line break, `<` or `>` makes no line. The host adapter checks the name again.
13. **The editor refuses what the Pulumi CLI reads in a different way.** The CLI reads the config key `size` as `<project>:size`, and it merges the value of a `<<` key also with no anchor. In both cases a file can hold a secret for the edited key that the editor does not see. So the editor refuses the file. It also refuses a number that loses digits in the CLI.

## Structure

- `internal/configedit` holds the editors. It has no I/O.
- `internal/writebacksvc` holds the executor: `job.Executor`, the worker of the deliver phase, and the handlers of `job.abandon` and `job.verify`. It uses the ports `job.Claimer`, `job.Recorder` and `forge.Forge`. `pkg/job` does not import a forge.
- An unexported type holds the checked delivery of a job: the base commit, the branch, the changes and the trailer. Only its constructor makes it, from a job whose edits pass `job.ValidateEdits` again. `Commit` and `FindCommit` take their arguments from this one value, so they never differ.

## Risks

- A commit with a wrong base overwrites a team push.
- An edit puts a secret in git in plain text.
- A forge secret reaches the job log.
- An edit puts the value of a sensitive OpenTofu variable in git. The server cannot tell from `*.tfvars.json` that a variable is sensitive. The guide says so. The console and the API give no value of an edit in a list, a log or an audit entry.

## Diagrams

After this change:

```mermaid
sequenceDiagram
Developer->>API: edit config value
API->>Forge: read head of the branch (base commit)
API->>Job: start write-back job
Job->>Forge: read files at base, commit to dustpan/job-ID with trailer
Job->>Forge: open review request
Forge->>API: pull request event
API->>Forge: read review request
API->>Job: merged
Forge->>CI: team CI applies after merge
CI->>API: final state version closes the job
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/forge]
P2[pkg/forge/forgetest]
P2 --> P1
```

States on main in the touched packages:

```mermaid
stateDiagram-v2
added
modified
deleted
renamed
pending
success
failure
error
open
merged
closed
unknown
```

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> queued
queued --> dispatched
dispatched --> running
running --> awaiting_state: delivered
running --> failed
awaiting_state --> awaiting_state: merged
awaiting_state --> succeeded: final state version
awaiting_state --> rejected: closed with no merge
awaiting_state --> expired
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| deliver retry bound | 5 | attempts | one write-back deliver phase |
| job expiry | 14 | days | one write-back job with no final state version |
| commit count | 1 | commits | one write-back job including retries |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph B1[Client to server boundary]
C[Developer] --> API[Tool-neutral API]
end
subgraph B2[Server to forge boundary]
API --> WB[Write-back deliver]
WB --> F[Forge]
end
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Client to server boundary | T | A caller edits a file outside the unit config or reads a secret from the job log. | authorize at point of use | Handler checks unit write grant and writes denial to audit log. | Edit without grant gets 403 and an audit entry. |
| Client to server boundary | T | A caller edits a file outside the unit config or reads a secret from the job log. | boundary check | Service refuses paths outside editable config files and outside the code location before any forge call. | Edit with dot-dot path is refused with no forge call. |
| Client to server boundary | T | A caller edits a file outside the unit config or reads a secret from the job log. | encode or contain | The reason of a job is a fixed text for each error class, with the file and the key and no value. | Forge error with secret leaves no secret in the job. |
| Client to server boundary | I | An edit in plain text replaces a `secure` value. | boundary check | The Pulumi editor refuses the key. | Edit of a `secure` value makes no commit. |
| Client to server boundary | E | A caller with only `unit:write-back` skips the review. | limit | The body has no field for the delivery, and the strict decode refuses an unknown field. | A body with `delivery` gets 400 and no job. |
| Server to forge boundary | S | A person pushes a commit with the trailer of a job. | fail closed | `FindCommit` checks the author, the committer, the verification and the keyed proof. The executor fails the job and writes a `security` audit entry. | A forged commit gives one audit entry, a failed job and no delivery. |
| Client to server boundary | E | A caller with `unit:define-steps` names a different branch, repository or connection in the start request. | limit | A request with edits and a location or a pool is refused. | A body with `edits` and `location` gets 400 and no job. |
| Client to server boundary | E | A writer of one stack edits the settings file of a different stack. | authorize at point of use | The path must be in the files of the unit and must be the file of the stack. | Edit of `Pulumi.prod.yaml` from the stack `dev` makes no job. |
| Server to forge boundary | T | A person retargets the review request, or removes the edit, and merges. | boundary check | The server checks the target, the branch, the repository and the values at the merge commit. | Such a merge ends the job `rejected`. |
| Server to forge boundary | S | A forged event reports a merge. | authorize at point of use | The server checks the signature, and then reads the review request from the host. | A signed event for an open review request changes no job. |
| Client to server boundary | T | A caller edits a file outside the unit config or reads a secret from the job log. | limit | ValidateEdits caps edit count and value size before the forge call. | Oversize edit batch is refused with no forge call. |
| Client to server boundary | T | A caller edits a file outside the unit config or reads a secret from the job log. | fail closed | Validation failure fails closed with no job and no forge call. | Invalid edit leaves no job and no commit. |
| Server to forge boundary | E | The server pushes a commit to the forge in a namespace with no runner pool for jobs (ADR 407 decision 5). | fail closed | The service reads the pools of the namespace at the edit request and again before the push. With no pool for jobs it returns `runner.ErrPoolRequired`, makes no forge write and writes an audit entry. The delete of the branch of a failed job needs no pool, because it takes back a write. | Edit with no pool gets 409 and no job. Deliver after the last pool is deleted makes no forge write and fails the job. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Validate edit | Edit fails validation | No retry. Caller fixes the path or value and sends a new edit. | No job starts. No forge call. |
| Read files at base commit | Base file read fails with retryable forge error | Retry with backoff within 5 attempts of the deliver phase. | Job stays running. No commit. |
| Check base against branch head | An edited key changed after the base | No retry. Caller rebases on the latest commit and sends a new edit. | Job is failed. No commit pushed. |
| Push commit with job trailer | Forge refuses the commit: `ErrRefused`, `ErrAuth`, `ErrNotFound`, `ErrConflict`, `ErrInvalid` or `ErrTooLarge` | No retry. Job fails with the class of the refusal. | Job is failed. No commit pushed. |
| Push commit with job trailer | `ErrUnavailable`: a transport error, a timeout, a rate limit or 5xx | Look for the commit, then retry with backoff. Fail after 5 attempts. | Job stays running during retries, then failed. At most 1 commit for the job. |
| Record commit in job | Server crashes after forge commit and before job record names the commit | The next claim finds the commit with `FindCommit` and records it. No second commit. | Job is awaiting-state with 1 commit recorded. |
| Find commit of the job | `ErrUntrustedCommit` | No retry. One `security` audit entry. | Job is failed. No delivery recorded. |
| Open review request | Server crashes after the commit | The next claim finds the commit, and `OpenReview` returns the open review request or opens it. | Job is awaiting-state with 1 review request. |
| Find review request | It is merged or closed before a takeover | No second commit. Record the delivery, and then the merge or the close. | Job is awaiting-state or rejected with 1 commit recorded. |
| Any step after the commit | The phase fails or a person cancels the job | `job.abandon` closes the review request and deletes the branch `dustpan/<job ID>`. | Job is failed or canceled. No open review request. |
| Record the merge | The event is lost, or the read fails | The durable operation of the event reads again. One read after the delivery and one catch-up read at the start of the server. | Job stays awaiting-state until the read. |
| Close job on next final state version | No final state version arrives | No retry of the commit. Job expires. | Job expires after 14 days. |

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026, recorded as ADR 407 decision 5: "Each feature that needs the server to act on a unit needs a runner." and "Without a runner, the feature is unavailable. The API says why". ADR 407 leaves open whether the gate checks a pool of the unit, a pool of the namespace or a runner that is online. This change checks the pools of the namespace.

- **Which phases act.** The deliver phase writes a commit to the forge, so the server acts. The server needs a runner pool for it. The record of the commit, the close on the next final state version and the expiry change records in the server only. They need no runner pool.
- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`write-back`). Both exist on main.
- **Why this code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **Where write-back runs.** The deliver phase still runs in the server on the durable runner, as ADR 101 decision 3 says. The pool is a condition of the feature. It does not move the deliver phase to a runner.
- **When.** The check runs at the job start route, POST /api/dustpan/v1/namespaces/{namespace}/jobs, before the server starts a job. It runs again in the deliver phase, before the push, because a person can delete the last pool after the start.
- **Retry after a crash.** On a retry of the deliver phase, the trailer scan runs first. When it finds the commit of the job, the server records that commit, whatever the pool state. The pool check runs only when no commit of the job exists, before the push. So the forge never holds a commit that no job record names.
- **Retry loop.** The loop of 5 attempts for a retryable forge error does not check the pool again. The check runs one time for each run of the deliver phase.
- **Failed check.** A failed check in the deliver phase makes no forge write, fails the job with the code, and writes an audit entry with the code. A read of the branch head for the trailer scan can come before it.
