## Context

Write-back is the executor that commits API config edits to the git host. It runs in the server on the durable runner, uses the Forge port, and the team CI applies the change.

## Decisions

1. **A review request is the default.** The delivery comes from the effective unit settings (`writeBack.delivery`). The built-in value is `review-request`: the executor commits to the new branch `dustpan/<job ID>` and opens a review request into the branch of the code location. `direct-push` is an option: the executor commits to the branch of the code location. The body of the start route has no field for the delivery. A body with edits cannot name a location or a pool either: both come from the unit settings, so a caller cannot send the push to a different branch, repository or connection. These rules, and the check of `writeBack.files`, belong to the REST route. Self-service starts its job in the process, for its own request file, with the delivery of the request (ADR 110 decision 5), and it does not change. The job fixes the delivery at start.
2. **The server fixes the base commit at start.** The planner reads the head of the branch of the code location and stores it as `Location.Revision`. The deliver phase reads each file at that commit, changes only the keys of the edits, and creates a missing editable file. So each run of the phase makes the same bytes, and the digest in the proof of the commit is the same for each try. The start makes the edit one time on the files at the base commit and throws the result away. An edit that cannot work, or that names a secret, is refused before the server stores it.
3. **A key that changed fails the job.** Before the commit, the executor reads the head of the branch. When the head is not the base, it reads the files again and compares the edited keys. A changed key fails the job, and the reason names the file and the key and no value. For a direct push, the adapter also refuses a branch that moved when the move touched a file of the commit (ADR 336 decision 4). The two checks do not rely on each other.
4. **One commit for each job.** On each claim for which `job.NeedsCommitLookup` is true, and after each failed commit call, the executor calls `Commits.FindCommit` on the branch that it commits to. It records a commit that it finds and makes no second one. For a review request, the executor first reads the review request of the branch in every state (NEW port method `Reviews.FindReview`), because a person can merge or close it, and the host can delete the branch, before a takeover. A review request of the branch that is merged or closed is final when it holds the commit of the job (`FindReviewCommit`), whoever opened it: the executor records the delivery and then the merge or the close, and makes no second commit. The executor records an open review request with a changed target too, and opens no second one. The time for `FindCommit` starts 10 minutes before the first claim of the deliver phase, so that a clock difference does not hide the commit. It does not start at the start of the job: a job can wait days for an approval, and the adapter reads 500 commits at most.
5. **An untrusted commit stops the job.** On `forge.ErrUntrustedCommit`, the executor writes one `security` audit entry with the job, the repository, the commit ID and the failed check, and with no text from the host. The entry comes before the end of the job, so no job ends without it. When the store then does not record the end, the next claim writes the entry again. It fails the job with a fixed reason and does not retry. A new version of the server that writes different bytes for the same edit also ends here. Golden files of the editors make such a change visible in review.
6. **The editors change bytes, not documents.** An editor finds the bytes of the value of one top-level key and replaces only them. Order, comments and formatting of the rest stay. After the change it parses both documents and checks that only the named keys differ. A file that it cannot edit this way (a duplicate key, an anchor, a flow map) is refused.
   - OpenTofu: `*.tfvars.json`. A key is the name of a variable.
   - Pulumi: `Pulumi.<stack>.yaml`. A key is a name in `config`, for example `app:size`. The editor refuses a value that has the key `secure` at any level, in the file or in the edit. An edit in plain text would put a secret in git.
7. **The merge and the close come from the host.** A verified pull request event names a review request. The server reads it with `ReadReview` and never decides on the event alone. A merge applies `merged` with the merge time of the host, when the review request is from the branch of the job in the same repository, its target is the branch of the code location, and the files at the merge commit have the values of the edits. Each other merge, and a close with no merge, applies `rejected` with a fixed reason. The values decide and not the commit, because a squash or a rebase makes a new commit.
8. **No merge is lost.** The server reads the review request one time after it records the delivery, because a merge can arrive first. The transaction that stores the receipt of an event starts a durable operation, so a read that fails tries again. A cancel and an expiry of a job that waits for its review request read the review request first, through a NEW field of the job service and of the reconcile that names no Git host. They make the same checks as decision 7. A good merge that they find is recorded, and the cancel is refused because the job delivered. A merge that fails a check ends the job `rejected`. When the read fails, the cancel or the expiry goes on: a person can cancel while the Git host is down. `job.abandon` then finds the merge, changes nothing on the Git host and writes an audit entry that names the merge commit. The same entry covers a merge between the read and the cancel. The timeout of the wait starts again when the server records the merge, so that a merge that an expiry finds does not expire at the next reconcile. One run of the reconcile starts no more reads after its reads took 10 seconds, so a slow Git host cannot stop the other jobs. A merge time is valid only between the delivery and 5 minutes after now. The event of a review request that ended starts `git-host.review-ended`. The name has no write-back in it, because one event starts one operation and a later feature can add its part. The operation reads the registration, the installation map and the primary installation again. It then selects the waiting jobs of the namespace by the number at the end of the review request address. A person can rename a repository, so a different repository name in the event does not stop the read. Such an event can also come from a different repository of the installation, where a person with no rights can close and open a review request again and again. So a namespace has a budget of 5 of these reads in one minute. When the Git host still says that the review request is open, the operation reads one time more. One catch-up read for each waiting job covers a lost event (ADR 299 decisions 29 and 30). It runs at the start of the server, and after a time in which the server could not record an event: a maintenance, or a store that did not answer. The server starts one read each 12 seconds, because a read costs three calls and all namespaces of the app share 80 in one minute. A connection with a token gets no events, so it has only these reads. The guide says that such a job can show an old state until the server starts again. "Plan again" (ADR 299 decision 30) is not part of this change, because a write-back job has no plan.
9. **A job that ends without success leaves no commit of its own on a new branch.** The commit comes before the record of the delivery, so the record cannot decide. The job store starts `job.abandon` for each end but `succeeded` of a write-back job with a review request whose deliver phase had a claim. This includes the end that a reconcile makes with no live executor. Main starts this operation today and nothing claims it, so this change adds the worker, in a pull request of its own.

   The transaction that records the begin of the commit also stores the intent in the job: the branch and the digest of the delivery. The base commit is in the job already. The operation works from this record and never builds a branch name. With no intent, nothing called the Git host, and the operation ends.

   With an intent, one look does these steps in this order:

   - It reads the review request of the branch. A merged one ends the look: nothing changes on the Git host, the result is `kept` with the merge commit in the reason, and an audit entry names the merge commit.
   - It looks for the commit of the job on the branch, with its proof. An untrusted commit ends the look: the branch and the review request stay, because they are the evidence.
   - An open review request that a different account opened, or that has a different target, ends the look. A person can open one from the branch, and it can hide the one of the job. The delete of the branch would close it, so the branch stays too.
   - When the commit of the job is there, it writes a comment that says why, and closes the open review request. A second comment is never written, because the comment has a marker.
   - It deletes the branch only when its head is the commit of the job, or the base commit. The adapter makes the branch at the base commit before it makes the commit, so a refused commit leaves a branch with nothing in it. A branch with another head stays. When a person replaced the history of the branch and the commit of the job is gone, the review request stays open too, because it shows the work of the person.

   The delete names the expected head, and the Git host refuses it when the head moved. So a push of a person is never lost. Before the delete, one transaction stores the state `deleting` in the job and writes the audit entry, which says that the delete of the branch at this head starts. A delete that the Git host refuses gets a second entry with the reason. A run that is already in `deleting` writes no second start entry. A run that finds `deleting` and no branch records `deleted`, so a stop between the two steps loses no record.

   A push in flight can land after the job ended. When the job has no record of a delivery, the handler waits until 2 minutes after the end of the job, which is longer than one call of the executor, and then does all steps of the look again. The second result replaces the first one, but `deleted` stays when the second look does not see the branch: no branch, no answer, no permission or no connection. The audit log has an entry for such a look. The wait is in the handler, because a durable operation has no start time.

   The operation tries 12 times, with a wait that grows to one hour. All tries together last longer than one hour, which is the longest wait that a Git host gives after too many calls. When the last try fails, the job says that the Git host did not answer, or that the server could not do the cleanup, and that the branch can still exist: the answer of a delete can be lost. An operation that the durable runner ends itself, after too many workers that stopped, records no result.

   Each change on the Git host has its entry before the call: `closing` before the close of the review request, and `deleting` before the delete. In maintenance mode the server can write no entry, so the operation waits and calls nothing.

   The start key of the operation holds the time of the end of the job. A restore can bring back a job that did not end and keep the finished operation of its earlier end. The next end of the job then starts a new operation, and an operation of an earlier end does nothing.
   One case stays open: a backup can hold a job that ended and has no result of its cleanup yet. When the restored server knows the operation as finished, no cleanup starts again. The job then shows no cleanup, and a person removes the branch.

   A direct push never starts this operation, because its branch is the branch of a person. The store does not start it, and the handler checks the delivery again and does not rely on the store.
   A direct push stays: a push cannot be undone. A server can stop after the push and before the record, and a person can cancel before a takeover. A live executor can also fail to learn the result of its push. A canceled job whose executor records the delivery waits for the state version, as ADR 100 decision 7 says. When the deliver phase of a canceled direct push began the commit and ends with no record of a delivery, the job ends `failed`, as ADR 464 decision 3 says, with a reason that says that it is not known if the commit is on the branch and names the trailer to search for. ADR 100 decision 7 holds: the job does not hide the commit.
10. **The files bind to the unit.** An edit must pass three checks: the path is in the effective `writeBack.files`, with the default file of the tool when the settings name none; its format is known; and for a Pulumi stack the file is the settings file of this stack. So a writer of the stack `dev` cannot edit `Pulumi.prod.yaml`.
11. **Each approver can read the edit.** A review request shows the values in git. A direct push shows them nowhere before the commit. So `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}/edits` returns the file, the key, the old value at the base commit and the new value. It needs the right to approve or to start that job, and each read writes an audit entry with no value. An approval belongs to one phase of one job, and no method of the job store changes the specification of a stored job. The base commit is fixed too. So the approval covers exactly what the approver read, and no hash is necessary. A conformance test sends jobs through the approval, the rejection, the claim, the release, the delivery, the cancel, the failure and the expiry, and checks that the specification stays the same. The access limits of the unit apply to the read, a job token cannot make it, and the reads of one connection have a budget of 5 in one minute, apart from the budget of the starts. The server answers a second read from its memory for 5 minutes, also after the connection of the job is removed, because the base commit and the edits never change. The check of the caller and the audit entry come before the lookup in memory. The server does not record that the approver read the values. The answer of the job names the files, the keys, the delivery and the route of the edits, so the approver knows that there is something to read.
12. **The address of the person.** The `Co-authored-by` line uses the no-reply address of the linked account, which hides the private address. The link must be of the kind GitHub and of github.com, and the connection must be on github.com too: the ID in the address is an ID of github.com, so the ID of a different host would name another person. The next choice is an email address that the sign-in verified. Main stores no such address, so this change does not use one, and issue #5630 holds that step. An address that is not verified could name another person, so it never goes into a commit. With no address, the message gives the display name and has no such line. The text of the commit and of the review request is fixed: the unit, the files, the keys, the job ID and the name of the person. It never holds a value or the reason of the start. A Git host acts on some text, for example `closes #12` or `@org/team`. So the server writes the name only when it has letters, marks, digits, spaces and `.`, `-`, `_`, `'`, `(`, `)` or `,`, and no reference of the form `GH-12`. Any other name makes no line and is not in the text. The unit, each path and each key pass the same kind of allowlist: letters, digits, `.`, `-` and `_`, with `:` for a key and `/` for a path and a unit, because the name of a Pulumi stack is `project/stack`. The rule for `GH-12` holds for them too. A value that fails is not in the text, and the text gives a count, for example `1 other key`. A name, a key or a path that starts with `www.` fails too, because a Git host makes a link of it. The host adapter checks the name again.
13. **The editor refuses what the Pulumi CLI reads in a different way.** The CLI reads the config key `size` as `<project>:size`, and it merges the value of a `<<` key also with no anchor. In both cases a file can hold a secret for the edited key that the editor does not see. So the editor refuses the file. It also refuses a number that loses digits in the CLI.

14. **A retry of a start gives the same job.** The server resolves the base commit and the delivery, and both can change between two tries. The store compares the whole specification for an `Idempotency-Key`, so the retry would fail. For a job with edits, the hash of the request and the stable ID of the unit decide. The hash covers each field that the caller sent, with the values of the edits, but it holds the name of the unit, and a person can make a unit again with the same name. The service looks up the key after the authorization and before the planner reads the settings or the Git host. So a retry works also while the host is down or after the last pool is gone. The lookup in the transaction of the store stays for two requests at the same time.
15. **A refused start costs the Git host little.** A start with edits reads the head of the branch and each file before it makes the job. The service checks the enforced gates before that read, and again after it. One namespace can start 5 edits in one minute with one connection, on each instance. The next one gets 429 `job.too-many-edits` and no call to the Git host. All namespaces of one GitHub App share 80 signed requests in one minute. A start uses four of them, a read of the values two, and a delivery three or four. The starts, the reads and the deliveries of one connection have a share of 5 each in one minute, so together they use at most 50 when no call needs a retry. Several namespaces together can still use up the 80. The answer then names the limit and the wait. The count is in memory: it protects the rate limit of the connection and is no access rule. A freeze is not checked early, because the store decides it, so a start in a freeze uses the budget.

16. **A delivery waits in the queue and keeps its tries.** A delivery above the share of its connection, or one that finds the budget of the app empty, gives the phase back with a wait (NEW port method `job.Claimer.Postpone`). The end of the claim, the wait and the count `Phase.Waits` are one transaction. The job stays `dispatched` with the wait reason `git-host-budget`, and the operation has a time before which no instance claims it. So the wait blocks no other connection, stays after a restart, and a person can cancel it. The share comes before the first call, so a wait for it costs no call. Each waiting delivery gets a time of its own, at most 10 minutes later, and asks again then. A wait for the budget of the app is one minute: the calls come free one at a time, and a delivery needs several. The number of waits has no limit, because the job is not at fault. A claim that only waited does not count for the lookup of an earlier commit or for the limit of the claims. The lookup still runs when the job has an intent or a record of the commit step, and when the operation had more claims than the row of the job shows, as after a restore. When a direct push began, each end of the job during a wait says that the commit can be on the branch: a cancel, an expiry, an enforced gate at the next claim and a lost operation. The reason of a refused claim names as many gates as fit in one audit entry and counts the rest, because a refusal that the audit log does not take would keep the job in front of the queue. A job that waits holds its unit. Each claim after a wait writes one audit entry, so a job that waits one minute each time writes at most 1,440 in a day.

## Contract

`job.Claimer.Postpone(ctx context.Context, c PhaseClaim, d time.Duration, why WaitReason) error`, with conformance cases in `pkg/job/jobtest`: it does what `Release` does, and no claim takes the phase before `d` passed on the clock of the store. `job.ErrInvalid` for a phase that is not a deliver phase, for a `d` that is not positive or is above one hour, and for a different reason than `git-host-budget`. The runner protocol has no route to it.

`forge.Reviews`, with conformance cases in `pkg/forge/forgetest`:

- `FindReview(ctx context.Context, repo, branch, target string) (got Review, own bool, err error)` returns the review request of the branch. When there is more than one, one into `target` comes first, then one that merged, then the open one, then the newest one. So a second one that a person opens from the branch does not hide the one of the job. A review request from a fork does not count, and one with a changed target does: the caller compares the target. `own` tells whether the account of the connection opened it. One of a person can come first and hide the one of the job, so a cleanup changes nothing when `own` is false. `CloseReview` also refuses the review request of a different account. `forge.ErrInvalid` for a name that is not a write-back branch or a target that is not a ref name, with no call. `forge.ErrNotFound` when there is none. `forge.ErrUnavailable` when the host has more than one page of them.
- `FindReviewCommit(ctx context.Context, repo, id string, d Delivery, since time.Time) (Commit, error)` finds the commit of the delivery from the head commit of the review request, because the branch can be gone. It makes the checks of `FindCommit` and returns its errors. `forge.ErrRefused` for a review request of another branch or of a fork.

- `DeleteBranch(ctx context.Context, repo, branch, head string) error` gets the new argument `head`, the commit that the branch must have. `forge.ErrConflict` when the branch has another head, also when it moved after a read, and the branch stays. The GitHub adapter uses the mutation `updateRefs` with `beforeOid`. After a delete that failed, only a read of the branch gives `forge.ErrNotFound`, because the host can answer "not found" to a credential for a branch that exists. The other checks and errors stay: the prefix, the default branch, a protected branch and an open review request.

The job model in `pkg/job`, with conformance cases in `pkg/job/jobtest` that run on SQLite and PostgreSQL:

- `Recorder.BeginCommit(ctx context.Context, c PhaseClaim, in DeliveryIntent) error`, and the same method on `RecordStore`. `DeliveryIntent` has `Branch` and `Changes`, the digest. It records the begin of the step `commit` and the intent in one transaction, with the rules of `BeginStep`. `ErrConflict` when the job has another intent. `BeginStep` refuses the step `commit` with `ErrInvalid`.
- `Store.SetCleanup(ctx context.Context, id ID, c Cleanup, fence namespace.Fence, e []audit.Entry) error`. `Cleanup` has `State`, `Reason` and `At`. `State` is `closing`, `deleting`, `deleted`, `absent` or `kept`. `Reason` is set only for `kept`. A write of `absent` over `deleted` or `deleting` changes nothing. `ErrInvalid` for a job that did not end, that succeeded, that is a direct push or that has no intent. It writes to an ended job with a fence and no event, as `SetVerification` does.
- `Job` gets the fields `Intent` and `Cleanup`.

The answer of a job gets the field `cleanup`: `{"state": "kept", "branch": "dustpan/<job ID>", "reason": "<text>", "at": "<time>"}`. It is absent when the job has no cleanup. `reason` is absent when the state is not `kept`.

`github.Prover` stays in the package of the adapter, because no other package of the port names it. Its conformance suite is `forgetest.RunProver`. It has the methods `Ready() bool`, `Seal(ctx context.Context, binding []byte) ([]byte, error)` and `Open(ctx context.Context, binding, proof []byte) (bool, error)`.

`POST /api/dustpan/v1/namespaces/{namespace}/jobs` gets the field `edits`: `[{"path": "prod.tfvars.json", "keys": {"size": 3, "old": null}}]`. A path is relative to the directory of the code location. `null` deletes the key. The start action is `unit:write-back`. The answers are the ones of the route on main, and 409 `runner.pool-required` with `feature=write-back`, 409 `job.git-host-refused`, 429 `job.too-many-edits` and 503 `job.git-host-unavailable`. A body with `edits` has no repeated and no unknown field.

`GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}/edits` answers 200 with `{"baseCommit": "<commit ID>", "edits": [{"path": "prod.tfvars.json", "key": "size", "before": 2, "after": 3}]}`. `before` or `after` is absent when the key does not exist there. For a `secure` value, `before` is absent and `"secret": true` is present. It has no paging and no ETag, and it sends `Cache-Control: no-store`. It needs `job:approve`, or `unit:write-back` on the unit. 403 without one of them, 404 for a job that the caller cannot see or that has no edits, and 503 when the Git host does not answer. When the base commit is gone from the host, the answer is 409 with the reason, and no value.

The answer of a job with edits gets the field `writeBack`: `{"delivery": "direct-push", "chosenBy": "unit-settings", "files": [{"path": "prod.tfvars.json", "keys": ["size"]}], "editsPath": "/api/dustpan/v1/namespaces/{namespace}/jobs/{job}/edits"}`. `chosenBy` is `unit-settings` for a job of the start route, also when the settings use the built-in value, and `request` for a job of Self-service. It comes from the source of the job, so the job stores no new field. The answer of the start also has `notice`, the text about plain text.

The job service and the reconcile in `pkg/job` get the field `Reviews`, a function `func(ctx context.Context, j *Job) (Change, bool, error)`. It returns `job.ReviewMerged` or `job.ReviewRejected` with a fixed reason, or false while the review request is open. It makes each check of decision 7. A closed review request, and a merge that fails a check, end the job `rejected`, also when a cancel or an expiry finds it. Each error means that the state is not known, and `pkg/job` treats a change of any other form as an error. The field is a function and not a named port, because the public SDK gets no new type that no option of the server takes. For this reason it has no conformance suite of its own: the suite of the job store has the cases of the expiry.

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
| deliver retry bound | 5 | attempts | one step of a write-back deliver phase |
| deliveries of one connection | 5 | deliveries in one minute | one server instance |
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
| Read files at base commit | The forge says that a file does not exist | The run lists the directory at the base commit. Only a directory that does not have the file proves it. | A file that the connection cannot see is never replaced. |
| Validate edit | Edit fails validation | No retry. Caller fixes the path or value and sends a new edit. | No job starts. No forge call. |
| Read files at base commit | Base file read fails with retryable forge error | Retry with backoff within 5 attempts of the deliver phase. | Job stays running. No commit. |
| Check base against branch head | An edited key changed after the base | No retry. Caller rebases on the latest commit and sends a new edit. | Job is failed. No commit pushed. |
| Push commit with job trailer | Forge refuses the commit: `ErrRefused`, `ErrAuth`, `ErrNotFound`, `ErrConflict`, `ErrInvalid` or `ErrTooLarge` | No retry. Job fails with the class of the refusal. | Job is failed. No commit pushed. |
| Push commit with job trailer | `ErrUnavailable`: a transport error, a timeout, a rate limit or 5xx | Look for the commit, then retry with backoff. Fail after 5 attempts. | Job stays running during retries, then failed. At most 1 commit for the job. |
| Push commit with job trailer | The result of a direct push is not known: the push gave no answer and the lookup does not find it, or the store does not record a push that the lookup found | No retry of the push. The reason names the trailer and says that the commit can be on the branch. | Job is failed, also after a cancel. |
| Run the deliver phase | The connection used its share, or the budget of the app is empty | The job waits in the queue, with no limit of the waits. A wait uses no try and is not one of the 10 claims below. | Job stays dispatched with the wait reason `git-host-budget`. |
| Run the deliver phase | An error of the server, or a panic | The next claim tries again. The job ends after more than 10 claims and more than 1 hour since the first one. A panic ends it after more than 10 claims. | Job stays running, then failed. |
| Record commit in job | Server crashes after forge commit and before job record names the commit | The next claim finds the commit with `FindCommit` and records it. No second commit. | Job is awaiting-state with 1 commit recorded. |
| Find commit of the job | `ErrUntrustedCommit` | No retry. One `security` audit entry. | Job is failed. No delivery recorded. |
| Open review request | Server crashes after the commit | The next claim finds the commit, and `OpenReview` returns the open review request or opens it. | Job is awaiting-state with 1 review request. |
| Find review request | It is merged or closed before a takeover | No second commit. Record the delivery, and then the merge or the close. | Job is awaiting-state or rejected with 1 commit recorded. |
| Any step after the commit | The phase fails or a person cancels the job | `job.abandon` closes the review request with a comment and deletes the branch of the intent, when its head is the commit of the job. | Job is failed or canceled, with the result of the cleanup. No open review request. |
| Record the merge | The event is lost, or the read fails | The durable operation of the event reads again. One read after the delivery and one catch-up read at the start of the server, after a maintenance, and after a time in which the store did not answer. | Job stays awaiting-state until the read. |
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
