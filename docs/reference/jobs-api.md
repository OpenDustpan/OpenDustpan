# Jobs API

A job is work that the server asks an executor to do on one stack or workspace: a plan, an
apply, a destroy or a refresh. The jobs API lets a person or a client start a
job, list jobs, read a job, its phases and the records of its phases, read
the log of a phase, and approve or reject a job that waits for approval.

Runners start plan jobs for OpenTofu workspaces and Pulumi stacks. The server does not start an
apply or a destroy yet, because two parts of the server are missing: the server cannot
give the code of the job to a runner, and it cannot check the claim on the resources
when a runner takes the apply phase. A start with the operation `apply` or `destroy` and no `edits`
fails with 422 and the code `job.no-source`, and the server writes a denied audit entry.
The message and the entry name each missing part. The server does the same check when a
runner claims a phase, so an apply job that is in the database already fails at the
claim. A start with the operation `refresh`
fails with 422 and the code `job.unsupported`. For a Pulumi stack, the runner supports
only a plan. The preview goes to the step log. To cancel a
job, see [Cancel a job](../guides/job-cancel.md). The [drift API](drift-api.md) starts a drift
check, which is a job with the operation `refresh` and the purpose `drift-check`.
The job document has the field `purpose` for such a job.

The audit entry for a new job includes a change with the key `policy-version`
when the policy supplies a version. The built-in policy writes
`approval-defaults` even for a plan. The value identifies the policy that
made the decision. It does not mean that the job needs an approval.

The steps of a job use a job token, not the token of the person who started the job.
[Jobs and agents](code-rules.md#jobs-and-agents) lists what a job token can do.
The field `tokenLimit` of [the job document](#the-job-document) shows it for one job.

## Paths

The paths of the API start with `/api/dustpan/v1`. Each path in this page is
relative to that prefix. The caller signs in as for the other APIs, with an
access token or a console session.

| Method and path | Action | Answer |
| --- | --- | --- |
| `POST /namespaces/{namespace}/jobs` | `namespace:read` on the namespace, and the action for the operation on the stack or workspace in the body | The new job, with status 201 |
| `GET /namespaces/{namespace}/jobs/{job_id}/edits` | `namespace:read` on the namespace, `job:read` on the stack or workspace of the job, and one of `job:approve` and `unit:write-back` on it | The old and the new values of the edits |
| `POST /namespaces/{namespace}/jobs/{job_id}/approvals` | `namespace:read` on the namespace, and `job:read` and `job:approve` on the stack or workspace of the job. To reject a job that another caller started, the caller also needs `job:cancel` on that unit | The job after the verdict, with status 201 |
| `POST /namespaces/{namespace}/jobs/{job_id}/apply-starts` | `namespace:read` on the namespace, and `job:read` and the start action of the job on the stack or workspace of the job | The job after the start, with status 201 |
| `GET /namespaces/{namespace}/jobs` | `namespace:read` on the namespace. The server also checks `job:read` on the stack or workspace of each job | A page of jobs, newest first |
| `GET /namespaces/{namespace}/jobs/{job_id}` | `namespace:read` on the namespace, and `job:read` on the stack or workspace of the job. A job token needs only `job:read`, for its own job | One job |
| `GET /namespaces/{namespace}/jobs/{job_id}/logs/{phase}` | `namespace:read` on the namespace, `job:read` on the stack or workspace of the job, and `job:read-logs` on the same object | The log of the phase, as a stream |
| `GET /namespaces/{namespace}/jobs/{job_id}/plan/summary` | `namespace:read` on the namespace, `job:read` on the stack or workspace of the job, and `job:read-plans` on the same object | What the stored plan of the job changes, with masked values |
| `GET /namespaces/{namespace}/jobs/{job_id}/proxy-records` | The same actions as for the log | A page of the requests that the steps of a phase sent through the job proxy |
| `POST /namespaces/{namespace}/jobs/{job_id}/plan/reveal` | The same as for the summary, and `unit:read-secrets` on the stack or workspace of the job | The same summary with the plain values |
| `GET /namespaces/{namespace}/jobs/{job_id}/attempts/{attempt}/invocations/{invocation}/unstored-state` | `namespace:read`, `job:read`, `unit:read` and `unit:read-secrets` on the stack or workspace of the job. A person only | The kept recovery file bytes, as `application/octet-stream`. Every answer writes a `reveal` audit entry |
| `POST /namespaces/{namespace}/jobs/{job_id}/attempts/{attempt}/invocations/{invocation}/unstored-state/store` | `namespace:read`, `job:read`, `unit:read-secrets`, `unit:write` and `unit:write-forced` on the stack or workspace of the job. A person only, and the `state.write` gate and manual lock checks apply | The job document after the recovery file becomes the next state version |

The recovery file routes exist only when the server keeps recovery files. The
get route answers 404 `job.not-found` for a missing job or an attempt and
invocation that do not name a receipt, and 404 `unstored-state.none` for a
lost receipt. Both routes refuse a job token. A store request sends
`{"sha256":"...","version":"..."}` with the reviewed lowercase SHA-256 and the
expected current state version, or an empty version for a workspace with no
state. The store answers 409 with `unstored-state.late`, `unstored-state.stored`,
`unstored-state.not-held`, `unstored-state.claimed` or `unstored-state.not-next`,
and 409 with the state lock code under a manual lock. A gate refusal answers
403 `access.denied`. The store never clears the change hold.

The store route takes the `Idempotency-Key` header. A repeat with the same key
and the same body gets the answer that the server stored with the store, with
the header `Idempotent-Replayed: true`, and writes no second version. The same
key with another request fails with 422 and the code
`request.idempotency-key-reused`. The server keeps the answer for 24 hours. A
server that keeps no records answers 400 with the code
`request.idempotency-key-unavailable`.

The server serves the `POST` route only when it has the stores of runners, the
inventory and the gates. Without them, the server serves the `GET` routes only. The
server serves the log route only when it has the stores that a log read needs: the
job store with its records, the blob store and the item keys.

A caller who cannot read the job gets the same 404 as for a job that does not
exist. The answer never tells that the job exists. This holds for a job ID that
is not valid, a job of another namespace than the one in the path, and a
caller who lacks `namespace:read` or `job:read`.

A caller who has `job:read` but not `job:read-logs` on the unit of the job gets 403 with the code
`access.denied` from the log route. The caller can see that the job exists, so the
answer does not hide it.

Any method other than `GET` on the path of one job gets 405.

## Start a job

A job needs a runner pool with the purpose `jobs` in the namespace.
Use the [command to make a pool](../guides/runner-pools.md#make-a-pool).

The body is one JSON object. A field that is not in the table fails the
request with 400, so a client cannot send the source kind, the executor, the
steps or the profiles of a job. The server sets them.

| Field | Content |
| --- | --- |
| `unit` | `tool` (`opentofu` or `pulumi`) and `name` of the workspace or stack to plan. For a stack, use `project/stack`. The name has no control character. |
| `operation` | `plan`. The server checks the action for `apply`, `destroy` and `refresh` before it refuses them with 422. The code is `job.no-source` for `apply` and `destroy` with no `edits`, and `job.unsupported` for `refresh`. An unknown operation gives 400 `job.invalid`. |
| `pool` | Optional. The name of a runner pool of the namespace. The pool runs jobs, not sweeps. With no pool, the server uses the only pool of the namespace that runs jobs. With no such pool, the start fails with 409 `runner.pool-required`. With more than one and no selection, it fails with 422 `job.unsupported`. A request that names a pool also needs `namespace:manage-runners` on the namespace. |
| `location` | Where the program and the config are in git. Give `repository` and `ref`. The fields `connection`, `directory` and `revision` are optional. The directory is relative and stays in the repository. The revision is a full commit ID of 40 or 64 lowercase hex digits. The `repository` is a path such as `acme/infra`, or an `https://` URL with no user name, password, query or fragment. The host of the URL is a DNS name. An IP address such as `10.0.0.5` or `[fd00::1]`, a number such as `2130706433`, and `localhost` are refused. Any other form fails with 400 and the code `job.invalid`. The error does not repeat the value. Other forms include `ssh://`, `file://`, `git@host:r.git`, and an `https://` URL with a user name or a password. The credential helper of the runner pool gives the credentials for the code. A request with no code location takes the code location of the settings of the unit. A unit with no code location in its settings fails with 422 and the code `job.unsupported`. A request that names a location, also one with only `revision`, needs `unit:define-steps` on the workspace. A request that names a `connection` also needs `namespace:use-git-host-connection`. A caller without a permission gets 403 before the location check. A request with only `revision` then fails the location check with 400 and the code `job.invalid`, because it has no repository. A `connection` must belong to the namespace. A request that names another one gets the same 403 as a refused workspace. The server checks `namespace:use-git-host-connection` on the namespace, not on one connection. With a `connection`, the server [fixes the commit of the job](#the-commit-of-a-job) at the start. |
| `requiredLabels` | Optional. An object of label keys and string values, for example `{"gpu": "a100"}`. A runner of the pool claims the job only when the runner has each label with the same value. The runner can have more labels. The server sets no default label: a request without the field requires no label. A key has 1 to 63 characters: lowercase letters, digits, `.`, `_` and `-`. A key starts and ends with a letter or a digit. A value has 1 to 63 characters: letters, digits, `.`, `_` and `-`. A request has at most 32 labels. A field that is `null` or is not an object fails with 400 and the code `job.invalid`. So does a value that is not a string. So does a key or a value that breaks these rules. The error does not repeat the value. The audit entry of the start has the change `required-labels` with the pairs in key order, for example `gpu=a100,zone=b`. |
| `edits` | Optional. A list of changes of the config files of the stack or workspace. With this field, the job is a write-back: the server commits the changes to git. See [Edit config values](#edit-config-values). |
| `reason` | Optional text for the audit entry. It has at most 500 characters and no control character. |

The handler checks the action before it calls the job service.
A caller with only the planner role can request a plan. The request must
use the configured code location and pool. An apply or destroy request of that caller
gives 403 `access.denied` and creates no job.

| Operation | Action on the stack or workspace |
| --- | --- |
| `plan` | `unit:run-plan` |
| `apply` or `refresh` | `unit:run-apply` |
| `destroy` | `unit:run-destroy` |
| `apply` with `edits` | `unit:write-back` |

The job service checks the request in this order.

1. The caller holds the action for the operation. The service checks the
   action before it looks up the stack or workspace. It checks the action
   again with the stable ID. An access limit can refuse the action.
2. The caller holds the extra actions of the fields that the request names:
   `namespace:manage-runners` for a pool, `unit:define-steps` for a location,
   and `namespace:use-git-host-connection` for the connection of a location. A caller without them learns nothing about the pools of the
   namespace.
3. The pool exists, runs jobs and belongs to the namespace. The connection of
   the location belongs to the namespace.
4. The server has each part that the operation needs. A start of an `apply` or a
   `destroy` with no `edits` that passes the checks above gets 422 `job.no-source` here, before any
   gate. Then no enforced gate covers the workspace at `change.propose` or `state.write`. For an
   apply and a destroy with no `edits`, this includes `change.planned` and `change.apply`.
   A start with `edits` changes the code in git and no resource, so it needs no such part.
   The server cannot evaluate these gates for a job yet, so it refuses the
   start with 403 and the code `job.gate-enforced`, and never skips a gate. The
   message names the gate. A gate in evaluate mode does not stop the start.
   The server checks these gates again at each claim of a phase by a runner,
   also at a takeover. A gate saved after the start fails the job at the
   claim, with a reason that names the gate (see the poll in
   [the runner API](runner-api.md)).
5. The approval defaults of the namespace, the collection and the workspace.
   A plan changes nothing, so it gets no approval gate.
6. The change freezes, the manual locks and the limits of open jobs. A manual
   lock or a job that holds the workspace queues the job with the wait reason
   `locked` or `unit-busy`. An active change freeze does not stop a plan.

A start writes one audit entry in the same transaction as the job. It names
the caller, the action, the workspace, the job ID, the source kind and the
reason. Each refusal of a start by a caller who may read the namespace writes
an entry of the refusal: a refused action, the policy, the agent mode, a
change freeze, the limit of open jobs, an enforced gate, a start that the
server cannot do, a start with edits that the Git host refuses or that is above
the limit of edits in one minute, a code location whose repository the server
refuses, a source filter that the server cannot read, a ref that does not exist,
a Git host that does not give the commit and the [limit of the starts that make
no job](#limit-of-the-starts-that-make-no-job). The
entry of a refused location has the action of the requested operation, the stack or
workspace and the reason "the repository of the code location is not valid".
It does not hold the repository. Another request that is not valid writes no
entry of a refusal.
A start with `edits` that fails because the Git host does not answer (503) writes
no entry of a refusal.
For one caller, one action and one namespace, the server writes the first
entry of each window and counts the others. A ref that does not exist, a Git host
that does not give the commit and the limit of the starts that make no job have an
entry of their own in each window. These entries do not hold the repository, the
ref or the commit of the request.

The job starts with the source kind `api`. The source kind `schedule` and the
other kinds are for features of the server that start jobs. No request of the
API can set them.

The server does not decide the steps from the request. For an OpenTofu
workspace, the plan steps are `tofu init -input=false` and
`tofu plan -input=false -out=tfplan`. They change no resource. For a Pulumi
stack, the runner runs `pulumi preview` for the stack of the job.

### Start a job of a workspace with a profile

A [profile attachment](profiles-api.md#attachments) can cover the
workspace, its collection or its namespace. The start then fixes the revision
of each attached profile and of each profile that it imports. A later change of
a profile applies to the next job.

The server gives the secrets of a profile only to reviewed code. A start of a
workspace with a profile needs all of these:

- The ref is in `protectedBranches` of the
  [source filter](source-filter-api.md) of the namespace.
- The location names no commit in `revision`.
- The connection and the repository are those of the settings of the workspace.
  The defaults of the namespace count too.

Otherwise the answer is 409 `job.secrets-withheld`, and the message names the
setting that differs. Another directory of the same repository passes: its code
is on the protected branch too. The server compares the path of the repository,
not an ID. After a rename on the Git host, another repository with the old path
passes this check. Change the settings of the workspace when you rename its
repository. The start also fails when
the job could not open one of the profiles, and the message names the
attachment. The server never starts such a job without its profile.

Each tool step of the job gets the values. The server opens the profile again for
each step, and checks these rules and the grants of the authority again. [Give a
profile to the jobs of a workspace](../guides/profiles-in-jobs.md) shows the steps.

### The commit of a job

A ref can point to another commit after the start of a job. When the location
names a `connection`, the server asks the Git host for the commit before it
makes the job, and keeps the commit in `location.revision` of the job. The plan
and the apply of the job then use one commit.

The server asks the Git host only after each other check of the start passed. It
waits at most 10 seconds. A start with `edits` is different: the server reads the
branch when it plans the job, and that commit is the commit of the job.

The field `location.revisionSource` of the job says how the server got the
commit:

| Value | Meaning |
| --- | --- |
| `branch` | The commit is the head of the branch with exactly the name in `ref`. |
| `ref` | The `ref` is the name of a tag, and no branch has that name. |
| `request` | The request named the commit in `revision`. The Git host has the commit. The server does not check that a branch of the repository holds it. |
| `server` | The server chose the commit for the job, for example as the base commit of edits. |

A location with no `connection` keeps the `ref`, and the server asks no Git
host. Such a location cannot name a `revision` for a job on a runner, because the
server gets the code of a commit only through a connection. The answer is 422 with
the code `job.unsupported`. A server that does not get code from a Git host gives
the same answer to a location with a `connection`.

The server finds a `ref` only by the exact name of a branch or a tag. It does not
find the ref of a pull request, such as `pull/7/head`.

A `ref` cannot be a commit ID or a part of one. Give the commit in `revision`.
A `ref` with the name of a protected branch must be a branch. In both cases,
the answer is 422 with the code `job.ref-not-found`.

The audit entry of the start names the `commit` and the `commit-source`. The
value `source-snapshot` is `linked` when the server gets the code of the job
from the Git host. If not, it is `none: the server does not get the code of
this job`. Only a job that does not run on a runner has this value.

### Limit of the starts that make no job

Each call to a Git host uses a budget that all namespaces share. So the server
limits the starts that asked the Git host and made no job:

| Count | Limit in 60 seconds |
| --- | --- |
| Starts of one caller, in all namespaces | 10 |
| Starts of all callers in one namespace | 30 |

A start that makes a job does not stay in the count. It counts only while it runs,
so one caller can have at most 10 starts at the same time that ask the Git host. A
start with no `connection` never counts. A start that the server refuses after the
question to the Git host stays in the count, for example a start that the limit
`job.limit` refuses. A retry that gets the job of its `Idempotency-Key` after the
question stays in the count too, because it made no job. A start with `edits`
never counts here: it has the limit of the code `job.too-many-edits`.

The jobs API, the drift checks and the triggers share the two counts:

- A caller at its limit gets 429 in every namespace.
- A namespace at its limit gives 429 to each of its callers, also to one who made no
  failed start. Three callers together can cause this. Starts in the other
  namespaces continue.
- A block ends at most 60 seconds after the starts that caused it. New failed
  starts can cause it again.

At a limit, the server does not ask the Git host. The answer is 429 with the code
`job.source-limit`, and the header `Retry-After` has the time to wait. No setting
changes the limits. Each server process has its own counts, and a restart sets them to zero.

### Edit config values

A start with `edits` changes values in the config files of a stack or
workspace. The guide [Edit config values through the API](../guides/unit-config-edits.md)
shows each step. The server writes them to git. No runner takes the job, but the
namespace must have a runner pool for jobs.

```json
{
  "unit": {"tool": "opentofu", "name": "net"},
  "operation": "apply",
  "edits": [{"path": "net.auto.tfvars.json", "keys": {"size": "large", "zone": null}}],
  "reason": "more memory"
}
```

`path` is relative to the directory of the code location. The file must be in
`writeBack.files` of the [settings of the unit](unit-settings-api.md). `keys` has
the key paths and the new values as JSON. The value `null` deletes the key. A
request has 1 to 64 edits, and an edit has 1 to 256 keys. Each file is in the
request one time, so `writeBack.files` limits the number of edits too. The operation is
`apply`. The body has at most 64 KiB, as for each start.

The values go into git in plain text. Each reader of the repository can see
them. Put a secret into a profile, not into an edit. The server refuses an edit
that replaces or writes an encrypted value of a Pulumi stack settings file. It
cannot find each secret in a value.

The settings of the unit give the connection, the repository, the branch and the
delivery. A request with `edits` that also has `location`, `pool` or
`requiredLabels` fails with 400 and the code `job.invalid`. The field `delivery`
fails with the same code in each start request.

| `writeBack.delivery` of the unit | What the server does |
| --- | --- |
| `review-request` (the default) | Commits to the new branch `dustpan/<job ID>`, and opens a review request into the branch of the code location |
| `direct-push` | Commits to the branch of the code location |

The answer has the field `writeBack`. It names the delivery, who chose it, the
files and keys of the edits, and the path of their values. It has no value. The answer to the start also
has the field `notice` with the text about secrets. The audit entry of the start
has the delivery, the repository, the branch, the base commit, and the keys of
each file. It has no value.

#### See the values of the edits

`GET /namespaces/{namespace}/jobs/{job_id}/edits` gives the old and the new value
of each key, so that an approver can read an edit before the approval. The field
`editsPath` of `writeBack` has this path.

```json
{
  "baseCommit": "3f786850e387550fdab836ed7e6dc881de23001b",
  "edits": [
    {"path": "net.auto.tfvars.json", "key": "size", "before": "small", "after": "large"},
    {"path": "net.auto.tfvars.json", "key": "zone", "before": "a"}
  ]
}
```

`before` is the value at the base commit. It is not there when the file does not
have the key. A `before` of `null` is a key with the value null. `after` is not
there when the edit deletes the key. For an encrypted value of a Pulumi stack
settings file, `before` is not there and `secret` is `true`. A number that JSON
cannot write, for example `017`, `1_000` or `.inf`, is a text.

A character that shows as nothing is a JSON escape in the answer, for example
`\u202e`, which changes the direction of the text. A JSON decoder turns the
escape back into the character. A client that shows the values must make such
characters visible again.

The caller needs `job:read`, and `job:approve` or `unit:write-back`. The
[access limits](gate-config-api.md) of the unit apply. A job token cannot read the
values. A person with `unit:write-back` can start an edit of any key of the
files in `writeBack.files`, and can then read the old value of that key here.
So this person can read each value of these files that is not encrypted.

The edits of a job cannot change after its start. So an approval of the job
covers the values that this route showed. Each request that the server allows
writes an audit entry with the action `job:view-edits` and no value, before the
server reads the Git host. The entry stays when that read fails, and when the
answer is 429. The server answers a second read of a job from its memory for 5
minutes, also when an administrator deleted the Git host connection in that time.
It checks the permission and writes the audit entry for each request all the same.
The answer has the header `Cache-Control: no-store`.

| Status | `errorCode` | Cause |
| --- | --- | --- |
| 400 | `job.invalid` | The server cannot read a file at the base commit, for example because it is too large or has a key two times |
| 403 | `access.denied` | The caller has neither `job:approve` nor `unit:write-back` |
| 403 | `gate.limited` | An access limit refuses the caller |
| 403 | `gate.rule-failed` | The server cannot evaluate an access limit |
| 404 | `job.not-found` | The job does not exist, the caller cannot read it, or it has no edits |
| 409 | `job.base-commit-gone` | The Git host does not have the base commit, or the connection cannot see the repository. Check the connection, then start a new job. |
| 409 | `job.damaged` | The server cannot read the stored job. `errorArgs` names its `unit` and `state`, see [damaged jobs](../guides/jobs.md#damaged-jobs) |
| 409 | `job.git-host-refused` | The Git host refused the connection or the repository |
| 429 | `job.too-many-edits` | The server reads the values of 5 jobs in one minute with one Git host connection, on each server instance. A second read of the same job in 5 minutes does not count. Wait one minute. |
| 503 | `job.git-host-unavailable` | The Git host did not answer. Retry the request. |
| 503 | `git-host.app-budget-spent` | The GitHub App used its limit of 80 signed calls in one minute on this server instance. All namespaces of the app share the limit. The message and the header `Retry-After` give the wait. See [the budget of the app](../guides/connect-github.md#the-budget-of-the-app). |

A retry with the same `Idempotency-Key` gives the first job, also when the
branch or the delivery of the unit changed since then.

### The review request of a write-back

A job with a review request waits as `awaiting-state`. The server reads the review
request from the Git host one time after the delivery. It reads it again after an
event of the Git host that says that the review request ended, when a server starts,
after a maintenance, before a cancel and before the job expires.

| What a person did | What the job does |
| --- | --- |
| Merged it into the branch of the code location, and the files have the values of the edits | The job gets `delivery.mergedAt` and waits for the state version. A cancel answers 409 with `job.wrong-state`. |
| Closed it with no merge | The job ends `rejected`. |
| Merged it into a different branch, or without the values of the edits | The job ends `rejected`. |

The values decide, and not the commit: a squash or a rebase makes a new commit. The
`reason` of the job says why it ended. A cancel that finds a closed review request answers 200, and
the job is `rejected`.

When the Git host does not answer in 10 seconds or gives an answer that is not valid,
the cancel or the expiry goes on. Then its audit entry says that the server could not
read the review request. A merge time before the delivery or after now is not valid.
The cleanup of the job then looks for a merge, and the audit log names it.
When the Git host is slow, the server expires fewer of these jobs each minute, so a
job can stay longer than 14 days.

### Retry a start

Send the header `Idempotency-Key` with 1 to 255 printable ASCII characters.
Two starts with the same key and the same body, from one caller, give one job.
The second answer has the same status and the header `Idempotent-Replayed:
true`. A retry starts nothing. The server checks the start actions of the caller
again and gives the first job, also when the settings of the workspace or a
profile changed since then. The server compares the whole request: the
workspace, the operation, the pool name, the required labels, the location, the
edits and the reason. The same key with another request fails
with 422 and the code `request.idempotency-key-reused`. A key belongs to its
caller: the same string from another caller makes another job. A key names its
job for 24 hours from the start of the job. After that, the same key starts a
new job. A retry gives the same job with the same commit, also after the branch
moved. A retry needs the permissions that the first job needs: a caller who lost one
of them gets 403 and not the job. [Job-start idempotency](job-start-idempotency.md) has the retention
and the retry steps.

### Answers

The answer to a start has the header `ETag` with the version of the job, in
quotes, and the header `Location` with the path of the job. The `GET` route
answers the `ETag` too.

Errors have the body `{"code": 400, "message": "...", "errorCode": "..."}`.
The `errorCode` is a stable code for a program.

| Status | `errorCode` | Cause |
| --- | --- | --- |
| 400 | `request.body-invalid` | The body is not one JSON object, has an unknown field, has no unit, or has more than 64 KiB |
| 400 | `request.idempotency-key-invalid` | The key is not valid, or there is more than one key |
| 400 | `job.invalid` | The operation, the unit name, the pool name, the required labels or the location is not valid |
| 401 | | The caller did not sign in |
| 403 | `access.denied` | The caller lacks the action for the operation, or lacks `namespace:manage-runners` for a pool, `unit:define-steps` for a location or `namespace:use-git-host-connection` for a connection. The connection of the location is not usable. |
| 403 | `access.ip-not-allowed` | The client address is outside the IP allowlist of the namespace |
| 403 | `gate.limited` | An access limit forbids the start |
| 403 | `gate.limit-principal` | An access limit covers the unit, and the server cannot evaluate a limit for this kind of principal yet |
| 403 | `gate.rule-failed` | An access limit failed to evaluate, so the start is refused |
| 403 | `job.policy-denied` | The policy refused the start. A job token cannot start a job, even when it holds the start grants. |
| 503 | `gate.unavailable` | An approval default lacks approver IDs, sets `freshAuthSeconds` to 0, or has an `unless` body. The message names the requirement. Change the default, and start the job again |
| 503 | `job.check-unavailable` | The server cannot read the unit. The server made no job, and its log has the cause. Another failed read can give another code. Send the request again. |
| 503 | `job.source-filter-unavailable` | Source filter of <namespace> is not available. Retry the start. |
| 422 | `job.ref-not-found` | The connection does not find the ref, the commit or the repository of the location. The server makes no job. Check the names and the access of the connection |
| 503 | `job.source-unavailable` | The Git host did not give the commit. The server makes no job. Start the job again after the time in the header `Retry-After` |
| 429 | `job.source-limit` | Too many starts of the caller or of the namespace asked the Git host and [made no job](#limit-of-the-starts-that-make-no-job). Start the job again after the time in the header `Retry-After` |
| 503 | `job.git-host-unavailable` | The Git host did not answer at the start of a write-back. The server made no job. Retry the start. |
| 503 | `git-host.app-budget-spent` | Only for a start with `edits`: the GitHub App used its limit of 80 signed calls in one minute on this server instance. All namespaces of the app share the limit. The message and the header `Retry-After` give the wait. See [the budget of the app](../guides/connect-github.md#the-budget-of-the-app). |
| 403 | `job.agent-denied` | The agent mode does not allow the start |
| 403 | `job.gate-enforced` | An enforced gate covers the workspace at a decision point that the job meets, or the server cannot read the gates. For a workspace with a profile, a gate at `profile.open` counts too |
| 404 | | The namespace does not exist, or the caller cannot read it |
| 429 | `job.too-many-edits` | A namespace can start 5 edits in one minute with one Git host connection, on each server instance. A refused start counts too. |
| 409 | `runner.pool-required` | The namespace has no pool for jobs or the selected pool cannot run jobs there. The error arguments are `purpose=jobs`, and `feature=job-start` or, for a request with `edits`, `feature=write-back`. |
| 409 | `job.git-host-refused` | The Git host refused the code location of a write-back, or the namespace does not have the connection. Check the connection, the repository and the branch in the settings of the unit. |
| 409 | `job.secrets-withheld` | A profile covers the workspace, and the code is not a protected branch of the repository of the workspace |
| 403 | `profile.attachment-authority` | The authority of an attachment does not exist, is disabled, or may not open the profile: authorize the attachment again |
| 409 | `profile.retracted` | The revision that a tag or an import names is retracted |
| 422 | `profile.secret-variable` | `exports.variables` holds a secret |
| 422 | `profile.final`, `profile.never-store`, `profile.reference`, `profile.import-cycle`, `profile.provider` | An attached profile replaces a final value, or exports a value marked never store. Or it reads a name that a job cannot read, imports itself, or has a provider block |
| 422 | `profile.limit` | The attached profiles are over a limit, for example 64 revisions in one job |
| 503 | `profile.unfinished` | An expression of an attached profile reached its time limit of 50 ms. The server can be slow, or the expression can need too much work: start the job again, or make the expression simpler |
| 404 | `profile.not-found` | An attached profile, its tag or a profile that it imports does not exist |
| 400 | `profile.invalid` | An attached profile is not valid for a job |
| 409 | `job.frozen` | A change freeze refuses the start |
| 409 | `namespace.fenced` | The primary installation of the namespace changed while the request ran: send the request again |
| 422 | `request.idempotency-key-reused` | The key names a job with another request |
| 422 | `job.no-source` | The job can change resources, and the server cannot give the code of the job to a runner yet. The message also names the check of the resource claim when that part is missing too. |
| 422 | `job.no-resource-claim` | The job can change resources, and the server cannot check the claim on the resources when a runner takes the apply phase yet |
| 422 | `job.unsupported` | The operation or the tool is not available in this version. The namespace has more than one pool for jobs and the start selects none. The request names no code location. |
| 429 | `job.limit` | The workspace has 16 open jobs, or the namespace has 1,000 |

## Approve or reject a job

A job with a gate of type `approval` in front of its current phase waits in the
state `awaiting-approval`. `POST /namespaces/{namespace}/jobs/{job_id}/approvals`
records the verdict of the caller on that gate. The route takes no
`Idempotency-Key` header. A request with the header fails with 400.

The body is one JSON object. A field that is not in this table fails the request.

| Field | Meaning |
| --- | --- |
| `verdict` | `approve` or `reject`. Any other value fails with 422 and the code `job.invalid`. |
| `planBinding` | The plan that the caller saw. Send it with `approve` when a plan phase comes before the current phase. It has the fields `plan`, `displaySha256`, `applySha256` and `stateVersion`. Take them from the plan in the job document: its `id`, the `sha256` of its `plan-display` part, the `sha256` of its `plan-apply` part, and its `stateVersion`. When you read the [plan summary](#read-what-a-job-will-change), copy its `planBinding` and not the values of the job document, which can hold a newer plan. A `reject` needs no binding. |
| `comment` | Optional text, at most 500 characters, with no control character and no line break. The server keeps it in the approval and in the audit log. |
| `machine` | Optional boolean. The server ignores the value. The credential of the caller determines whether this is a machine approval. |
| `for` | Optional list of strings. The server ignores the list. It selects the requirements that the caller can satisfy. |

The server applies these rules in this order. The first rule that fails ends
the request, and the server writes nothing to the job.

1. The caller needs `job:read` and `job:approve` on the stack or workspace of the job.
   A caller who cannot read the job gets 404.
2. The job must wait for approval. A job that ended answers 409 with the code `job.finished`.
   A job in another state answers 409 with the code `job.not-awaiting-approval`.
3. The approval of a `destroy` job needs a fresh MFA step of the caller, at most 15
   minutes old. A gate with `freshAuthSeconds` needs an MFA or SSO step in its window.
   The person who started the job and a person who approved the phase already get the
   answer of rule 5 or 6 instead. A rejection needs no step. These rules apply only
   while `freshAuthEnabled` is on.
4. An agent cannot approve. An agent can reject. An approval with an access token
   counts only for a gate that names the principal in `machineIds`, has no window
   and has `humansOnly` absent or false. A machine that started the job cannot
   approve it, even when the gate has `allowSelf`.
   Any other token answers 403. A job token and a trust token cannot approve.
5. The person who started the job cannot approve it, also when an agent started it for that
   person, unless the gate has `allowSelf`. That person can reject.
6. A person who approved this phase already cannot approve it again. The server answers 409
   with the code `job.already-approved`. A person who approved can still reject.
7. A gate that names users or groups accepts a named user or an active member
   of a named group. The server compares stable IDs at approval. A disabled
   user or a suspended membership cannot qualify through that entry. A new
   account or group with the same name has a different ID. Missing IDs or a
   failed directory read cause a 403 with the code `access.denied`.
8. The plan binding must be the binding of the stored plan. Another plan answers 409
   with the code `job.plan-changed`. A plan that is older than 24 hours, or that the
   server redacted, answers 409 with the code `job.plan-stale`. A job that waits for a
   plan that was never stored also answers `job.plan-stale`. If the state of the unit
   changes after the plan, the server finds it when it dispatches the apply phase, and
   the dispatch refuses the approvals then.

One approval keeps the job in `awaiting-approval` until the gate has all the approvals
that it needs from distinct principals. Two tokens of one machine count as one
approver. The last approval moves the job to `queued`. A rejection moves the job to `rejected` at once. A caller with `job:approve` on the unit
can reject, including a caller who cannot fill any gate, because a rejection only
stops the change. A caller who did not start the job also needs `job:cancel` on the unit.
Without it the answer is 403 with the code `access.denied`, and it names `job:cancel`. Each verdict adds one entry of the kind `change` to the audit log of the namespace. The
entry has the caller, the verdict, the phase, the comment and the event that followed.

A refusal with the code `access.denied`, `job.no-requirement`, `job.agent-denied`, `job.self-approval`,
`job.already-approved`, `mfa.fresh-step-required`, `job.plan-changed` or `job.plan-stale` adds one entry with the outcome
`denied` to the audit log. A request that is not valid, a job that does not wait, and a
version conflict add none.

With the setting `freshAuthEnabled` on, the approval of a destroy needs a recent passkey or MFA step of the
console session. Without one, the server answers 403 with the code `mfa.fresh-step-required` and changes
nothing. For a console session, the field `reauthenticate` names `/api/dustpan/v1/sign-in/passkey/begin`, the
sign-in with a passkey. A request with an access token gets no such field. The message names the ways to enroll
the first factor. A rejection of a destroy needs no step. The approval of a
requirement with `freshAuthSeconds` needs a step that is not older than that window. Its refusal has the same
code, and the field `reauthenticate` names the sign-in at the identity provider when that gives the step.
See [Destroy approval and the fresh step](../guides/approval-rules.md#destroy-approval-and-the-fresh-step).

Example:

```text
POST /api/dustpan/v1/namespaces/acme/jobs/job-4kd9q2m7xw1ztr8bnhyc/approvals
{
  "verdict": "approve",
  "planBinding": {
    "plan": "pln-3fa7c1d0e9b24a68",
    "displaySha256": "5d41402abc4b2a76b9719d911017c592a0f1a5d0cc66a4fbb4a47ab1d53f1c8e",
    "applySha256": "7d793037a0760186574b0282f2f435e7b5e3b4d5a3c8c2a9f6c1e0d4b8a79f21",
    "stateVersion": "sv-17"
  },
  "comment": "The plan adds two subnets and changes nothing else."
}
```

The answer is the job document with status 201 and the header `ETag`.

| Status | `errorCode` | Cause |
| --- | --- | --- |
| 400 | `request.body-invalid` | The body is not one JSON object, has an unknown field, or has an `Idempotency-Key` header |
| 401 | `auth.unauthenticated` | The caller did not sign in |
| 401 | `session.ended-by-time` | The console session of the caller ended by its idle limit or its maximum length |
| 403 | `access.denied` | The caller lacks `job:approve` on the unit, or lacks `job:cancel` for a rejection of a job that another caller started |
| 403 | `job.no-requirement` | The caller cannot fill any requirement of the phase. For example, each requirement names only machines and the caller is a person. Or no requirement names the machine that calls. The message names the requirements |
| 403 | `job.agent-denied` | An agent tried to approve |
| 403 | `job.self-approval` | The person or machine that started the job tried to approve it. Only a person can use `allowSelf`. |
| 403 | `mfa.fresh-step-required` | The approval of a destroy has no fresh MFA step. Or the step of the caller does not meet the `freshAuthSeconds` of any requirement. Or each requirement that names the machine has a window |
| 404 | `job.not-found` | The namespace or the job does not exist, or the caller cannot read it |
| 409 | `job.already-approved` | The caller approved this phase already |
| 409 | `job.not-awaiting-approval` | The job waits for no approval |
| 409 | `job.finished` | The job ended |
| 409 | `job.plan-changed` | The plan binding is not the binding of the stored plan |
| 409 | `job.plan-stale` | The stored plan is too old, the server redacted it, or no plan exists |
| 409 | `job.conflict` | The job changed while the request ran: read the job again |
| 409 | `job.damaged` | The stored job cannot be read. Only the cancel route serves it. `errorArgs` names its `unit` and `state`, see [damaged jobs](../guides/jobs.md#damaged-jobs) |
| 413 | `request.body-too-large` | The body has more than 16 KiB |
| 422 | `job.invalid` | The verdict is not `approve` or `reject`, the comment is not valid, or a text of `planBinding` is too long |

## Start an apply after a warn

When a gate gives the result `warn` for a stored plan, the job waits with
`plan-gates`. A person reads the plan and the decision, and then starts the
apply:

```sh
curl -X POST -H "Authorization: Bearer $DUSTPAN_TOKEN" -H "Content-Type: application/json" \
  -d '{"decision":"gdr-4kd9q2m7xw1ztr8bnhyc"}' \
  "$DUSTPAN_URL/api/dustpan/v1/namespaces/acme/jobs/job-4kd9q2m7xw1ztr8bnhyc/apply-starts"
```

`decision` is the `record` of the `decision` of the apply phase. The caller needs
the action that starts such a job: `unit:run-apply`, or `unit:run-destroy` for a
destroy. The field `startAction` names it. The person who started the job can
start the apply too.

The server has no source for the input keys of a change yet, so
`context.change.available` is `false` and each key set is empty. A gate that
reads the keys uses its guard for unknown keys. A plan decision error still
keeps the job waiting.

Only a person can do this, with a console session or an access token of their
own. An agent principal, a service, a job and a CI token cannot, and the
bootstrap administrator token cannot. The server cannot see which program uses an
access token: a program with the access token of a person starts the apply as that
person.

The route takes the `Idempotency-Key` header. A repeat with the same key and the
same body gets the answer that the server stored with the start, with the header
`Idempotent-Replayed: true`, and starts nothing. A repeat needs `job:read` only. The
answer is the job as the start stored it, so read the job for its state now. The
server keeps the answer for 24 hours. After a 403 or a 409, you can send the
request again with the same key.

The start does not replace an approval. A job with approvals waits for them after
the start. The start holds for this plan only: when the job plans again, the gates
decide the new plan, and the start is gone. As with an approval, the start
still counts when the person is disabled later. The audit log names the person and the
decision record.

A refusal with the code `access.denied`, `job.person-needed`, `job.plan-changed` or
`job.plan-stale` adds one entry with the outcome `denied` to the audit log. A request
that is not valid, a job that does not wait, and a version conflict add none.

| Status | Code | Reason |
| --- | --- | --- |
| 400 | `request.idempotency-key-invalid` | The `Idempotency-Key` header is not one valid key |
| 400 | `request.idempotency-key-unavailable` | The server keeps no `Idempotency-Key` records: send the request without the header |
| 403 | `access.denied` | The caller lacks the start action on the unit |
| 403 | `job.person-needed` | The caller is not a person, or the server finds no active record of them. A user of the development sign-in gets this code on a production installation too |
| 404 | `job.not-found` | The namespace or the job does not exist, or the caller cannot read it |
| 409 | `job.wrong-state` | The job does not wait for a person after a `warn`, it ended, or its stack or workspace is deleted |
| 409 | `job.plan-changed` | The job has another decision now: read the job again |
| 409 | `job.plan-stale` | The state changed after the plan, or the server redacted the plan |
| 409 | `job.conflict` | The job changed while the request ran: read the job again |
| 409 | `job.damaged` | The stored job cannot be read. Only the cancel route serves it |
| 409 | `request.idempotency-key-in-progress` | The first request with this `Idempotency-Key` has not ended: send it again later |
| 409 | `request.idempotency-key-lost` | A newer request took the `Idempotency-Key`. The server stored nothing |
| 422 | `job.invalid` | `decision` is not the ID of a decision record |
| 422 | `request.idempotency-key-reused` | The `Idempotency-Key` was used with another request |

## List jobs

`GET /namespaces/{namespace}/jobs` answers a page of the jobs of the namespace,
newest first. The page holds only the jobs whose stack or workspace the caller
can read with `job:read`. A job that the caller cannot read is not in the page.
Each job has the form of [the job document](#the-job-document).

| Query value | Meaning |
| --- | --- |
| `unit` | Keep the jobs of the stack or workspace with this unit ID |
| `status` | Keep the jobs in this state, for example `running` or `failed`. Give the value more than once to keep the jobs in any of the states |
| `purpose` | Keep the jobs with this purpose. The only value is `drift-check` |
| `trigger` | Keep the jobs that the run trigger with this ID started |
| `pageSize` | The largest number of jobs on the page, from 1 to 200. The default is 50 |
| `pageToken` | The `nextPageToken` of the page before, for the same query |

The answer is `{"jobs": [...], "damaged": N, "damagedJobs": {"rows": [...]}, "nextPageToken": "..."}`.
The list `damagedJobs.rows` holds the stored rows that the page read and that the server
cannot read, for the units that the caller may list. Each entry has `id`, `reason`,
`state` and `unit`. The field `damaged` is the number of these entries. See
[damaged jobs](../guides/jobs.md#damaged-jobs). For a damaged job whose stack or
workspace is deleted, `unit` has `"deleted": true`, and `tool` and `name` are
empty. The answer of a cancel has the same `unit`. The field `nextPageToken`
is not in the answer of the last page. The token is opaque: the server seals its cursor, so a token never names a job. A token works for the query that made it. A
token that was changed, or that another query made, gets 400 with the code
`request.page-token-invalid`. A value that is not valid gets 400 with the code
`request.invalid-query`. One request reads at most 2,000 jobs from the store. When it
reaches that limit, the page can hold fewer jobs than `pageSize`, and it still has a
`nextPageToken`. Continue with the token.

## Read the proxy records of a job

`GET /namespaces/{namespace}/jobs/{job_id}/proxy-records` reads the requests that
the steps of one phase sent through the job proxy. See
[Read the requests of a job through the job proxy](../guides/job-proxy-records.md)
for an example and the fields of the answer.

| Query value | Content |
| --- | --- |
| `phase` | `plan`, `apply` or `deliver`. Required. |
| `after` | The `seq` of the last record that the client has. The default is `0`. |
| `limit` | The largest number of records on the page, from 1 to 1000. The default is 100. |

A value that is not valid gets 400 with the code `request.invalid-query`. A phase
that the job does not have gets 404 with the code `job.log-not-available`. Records
whose retention period ended get 410 with the code `job.log-gone`. A read counts
as an open stream while it runs, so it has the two limits of open log streams. It also
has the time limit of a log stream, 10 minutes. At this limit, or when the server
stops, the answer is 503 with the code `job.records-read-stopped` and no record.

## Read a job log

`GET /namespaces/{namespace}/jobs/{job_id}/logs/{phase}` streams the log of one
phase. The `phase` is `plan`, `apply` or `deliver`. The log is the logs of the
steps of the phase, in the order of the step records.

The answer has the content type `application/x-ndjson`: one JSON object on each
line. Each line of the log is one entry:

```json
{"seq": 1, "step": "plan", "text": "Initializing...\n"}
```

- `seq` counts the entries of the phase from 1. A line that is longer than
  16 KiB is in more than one entry. A byte that is not UTF-8 is in `text` as
  U+FFFD.
- A last line with no newline is sent when the log of its step closes.

When the phase runs, the stream stays open and sends new entries when they are
stored. When the phase ended and the stream sent all of the log, the last line is
`{"done": true, "last": 2}`, where `last` is the `seq` of the last entry. A stream
that ends with no `done` line is not complete.

To continue after a break, send the query value `after` with the `seq` of the last
entry that the client has. The stream starts with the next entry. The default is
`0`. A value that is not a whole number from 0 gets 400 with the code
`request.invalid-query`.

The server checks each chunk of the log before it sends the bytes of the chunk.
A stream has these limits:

- A stream lives at most 10 minutes. At that limit, the last line is
  `{"done": false, "last": 2, "resume": true}`. Open the stream again with
  `?after=2`, where `2` is the `last` value.
- When the server stops, the stream ends with the same `resume` line.
- The server sets a time limit of 30 seconds on each write. A client that does
  not read ends its stream at that limit.
- The server checks `namespace:read`, `job:read` and `job:read-logs` again at each
  poll. If the caller lost one of them, the stream ends with an error line with
  the reason `access.denied`.
- A principal can have 8 open streams, and the server can have 256. A stream over
  a limit gets 429 with the code `job.limit`. Close a stream and try again.

When a chunk fails its check, or the log was redacted, the stream ends with the line
`{"error": {"reason": "...", "message": "..."}}` and no `done` line. The status is
200 by then, so a client must read the last line. The `reason` is a code of the catalog. The server never sends the bytes
of a chunk that failed its check.

| Status | `errorCode` | Cause |
| --- | --- | --- |
| 400 | `request.invalid-query` | The `after` value, or the `phase` or the `limit` of the proxy records, is not valid |
| 403 | `access.denied` | The caller has `job:read` but lacks `job:read-logs` |
| 429 | `job.limit` | The principal has 8 open log streams, or the server has 256 |
| 404 | `job.not-found` | The namespace or the job does not exist in the path, the phase is not `plan`, `apply` or `deliver`, or the caller cannot read the job |
| 404 | `job.log-not-available` | The phase did not start, so it has no log yet |
| 409 | `job.damaged` | The stored job cannot be read. Only the cancel route serves it. `errorArgs` names its `unit` and `state`, see [damaged jobs](../guides/jobs.md#damaged-jobs) |
| 410 | `job.log-gone` | The retention period of the proxy records ended |
| 503 | `job.records-read-stopped` | The read of the proxy records reached its time limit, or the server stops. Send the request again |

## Redact a job log

`POST /namespaces/{namespace}/jobs/{job_id}/log-redactions` replaces text in a
log version. The caller needs `job:read` and `unit:redact` on the unit. The
[jobs guide](../guides/jobs.md#redact-a-log) has the body, the answer and the
steps. These two answers have a code of their own:

| Status | `errorCode` | Cause |
| --- | --- | --- |
| 400 | `job.log-match-not-found` | One or more matches are not in the log. The log did not change. `errorArgs` has `unmatchedCount`, the count of these matches, and `sentCount`, the count of all matches. `positions` has the positions of the first 10 of them as numbers. The first substitution is 1. A caller with no `job:read-logs` on the unit gets `job.invalid` with none of these fields |
| 409 | `job.log-other-redaction` | An earlier redaction replaced this log version with another text than this request makes. The old version is redacted now, and the current version did not change. Read the log again and send a new redaction for what it shows |

## Read what a job will change

`GET /namespaces/{namespace}/jobs/{job_id}/plan/summary` shows the stored plan of
a job. The answer has the same form for a plan of Pulumi and for a plan of
OpenTofu. It shows the plan of the newest plan phase, and never an older one.
The default Pulumi preview writes to the step log and stores no plan for this route.

The query takes `pageSize`, from 1 to 200 changes with 50 as the default, and
`pageToken`. A page with large values can have fewer changes, so read pages until
`nextPageToken` is missing. A page token works for one plan only. When the job has a new plan,
the server refuses the token of the old plan.

| Field | Contents |
|---|---|
| `planBinding` | The plan ID, the hashes of its parts and the state version. Send it back as the `planBinding` of an approval, so that the approval binds to the plan that you read |
| `tool` | `Pulumi` or `OpenTofu` |
| `revealed` | `false`: the values are masked |
| `createdAt`, `expiresAt` | The time of the plan and the end of its retention period. An approval takes a plan for 24 hours only, see `job.plan-stale` |
| `counts` | The number of changes of each kind in the whole plan |
| `needsAttention` | The number of changes that need attention in the whole plan. Each change needs it, except a create, an update or a read that does not also move or import |
| `unknownValues` | The number of values that the tool knows only after the apply |
| `notListed` | The number of `outputs` that change and of resources with `drift`. The plan holds them, and `changes` does not list them. A count that the plan does not tell is missing. A Pulumi plan tells neither |
| `changes` | The changes of this page |
| `nextPageToken` | The token of the next page. The last page has none |

A change has the `address`, the `type` and the `kind` of the resource. The kind is
`create`, `update`, `replace`, `delete`, `read`, `forget`, `move`, `import` or
`unknown`. For the kind `unknown`, `toolAction` holds the action in the words of
the tool. The kind has two causes, and such a change always needs attention:

- The server does not know the action.
- The tool says that nothing changes (`no-op` or `same`), but a value of the
  resource differs or is unknown. A provider of Pulumi can decide again when it
  knows the value.

`replaceOrder`, `movedFrom` and `importing` give more facts about a change. When a
change has `deposed`, it is about an old copy of the resource that a failed
replacement left behind, and not about the live resource. `deposed` holds the key
that the tool gives the copy.

`values` lists the values that change, each with its `path` and with the sides
`before` and `after`. The path is a JSON pointer in the resource. For Pulumi, the
path of an input starts with `/inputs`, and an option has a path such as
`/protect`. The `state` of a side is one of these:

| State | Meaning |
|---|---|
| `value` | `value` holds the value |
| `masked` | The server does not show the value. `reason` is `sensitive` when the tool marks the value as sensitive, or when the value holds a copy of a sensitive value. It is `unclassified` when the server cannot tell if the value is sensitive. It is `not-stored` when the tool left the value out of the plan. A value that is `not-stored` can also be unknown: Pulumi writes the same text for both |
| `unknown` | The tool knows the value, or a part of it, only after the apply. When the server also masks this side, `reason` says why. `hiddenPart` is `true` when the plan holds a part of that value, also when there is no `reason`. A null and an empty object or list do not count as a part. When there is no `reason`, the reveal does not show that part either. When there is a `reason`, the reveal lists only the values that differ, so it shows that part only when the change changes it. It does not show the part when the two sides have different types, for example a text and an object. It also does not show a part that is more than 32 levels deep or has a path of more than 1024 bytes |
| `absent` | This side has no value |
| `omitted` | The value is larger than 16 KiB, so no answer shows it. `size` is its size in bytes |

`unknownValues` of a change counts its unknown values, and `valuesOmitted` counts
the values that the list leaves out because it is full. A list holds 200 values.

| Status | Code | When |
|---|---|---|
| 400 | `request.invalid-query` | The `pageSize` value is not valid |
| 400 | `request.page-token-invalid` | The page token is not valid, or it belongs to another plan. Start again without it |
| 403 | `access.denied` | The caller has `job:read` but lacks `job:read-plans` |
| 404 | `job.not-found` | The namespace or the job does not exist, or the caller cannot read the job |
| 404 | `job.plan-not-available` | The job has no stored plan, or its plan phase still runs or failed. The plan of a failed phase can be incomplete. The code also covers a plan for which the runner stored no readable part. Wait until the phase ends. If it failed, read its log |
| 409 | `job.damaged` | The stored job cannot be read. Only the cancel route serves it. `errorArgs` names its `unit` and `state`, see [damaged jobs](../guides/jobs.md#damaged-jobs) |
| 410 | `job.plan-redacted` | The plan was redacted, or the server deleted it after its retention period. Start a new job |
| 422 | `job.plan-too-large` | The plan is larger than 64 MiB, or it has too many changes or values. Read the log of the plan phase |
| 422 | `job.plan-unreadable` | The server cannot read the plan. This does not mean that the plan changes nothing. Read the log of the plan phase |
| 429 | `job.limit` | 2 plan reads of the principal, or 4 of the server, run now. The code also covers 4 open requests of the principal, or 32 of the server. Summary and reveal share these limits. Send the request again later |

Each answer has `Cache-Control: no-store`.

Known limit: the server serves 32 of these requests at one time, and the write of an
answer can take 30 seconds. Eight principals that do not read their answers can use
all 32 places. Other callers then get 429 until a place is free.

### Read the plain values

`POST /namespaces/{namespace}/jobs/{job_id}/plan/reveal` answers the same summary
with `revealed: true` and with the values that the summary masks. Each page
writes one audit entry of the kind `reveal` with the action `unit:read-secrets`
and with the plan ID as the version. When the server cannot write the entry, it
answers 500 and no value.

The body has one field, `plan`. It is the ID of the plan that you look at, from
`planBinding.plan` of the summary. The query takes the same `pageSize` and
`pageToken` as the summary.

When the installation has the setting `freshAuthEnabled` on, the reveal needs a
console session with a fresh sign-in: with a passkey, with a second factor or with
single sign-on. A password alone is not enough. An access token then gets 403. With a
fresh-authentication window of 0, no sign-in is fresh enough, and the server
refuses each reveal.

The route gives the errors of the summary, and these:

| Status | Code | When |
|---|---|---|
| 400 | `request.body-invalid` | The body is not one JSON object with the field `plan` only, or it took more than 10 seconds |
| 403 | `access.denied` | The caller lacks `job:read-plans` or `unit:read-secrets` |
| 403 | `mfa.fresh-step-required` | The reveal needs a fresh sign-in. The first refusal in a minute writes an audit entry, and the next ones add to its count |
| 409 | `job.plan-changed` | The job has another plan now. Read the summary again |
| 413 | `request.body-too-large` | The body is larger than 1 KiB |
| 422 | `job.invalid` | `plan` is missing |

A plan does not hold each value. The Pulumi CLI writes `[secret]` in place of a
secret, so the server cannot show it: the value stays `masked` with the reason
`not-stored`. A value with the reason `unclassified` also stays `masked` when the plan
does not hold it in a form that the server can read. A value above 16 KiB is
`omitted` here too.

## What the server does with a job on its own

The server runs the schedule `job.reconcile` once each minute. One instance
runs each tick. The schedule does these steps in this order:

1. It ends each job that is `dispatched`, `running` or `canceling` while the
   durable operation of its phase ended with no result for the job, or does not
   exist. A restore of a backup makes jobs of the second kind. A `dispatched`
   job or a `running` job ends `failed`. A `canceling` job ends `canceled`,
   unless a step that changes resources, a direct push or the open of a review request began. Then it ends `failed`.
   A direct push does not count when the server recorded that it made no commit.
   When none of these began, the `reason` of a job of the second kind says that a
   restore ended the job and what to examine. Another `canceling` job that ends
   `canceled` keeps the reason of its cancel.
2. It ends each job that stays too long in one state, with the state `expired`
   and a `reason` that names the state and the time. A job does not start again
   after this. The limits are 7 days for `queued`, 1 day for `dispatched` and
   14 days for `awaiting-state`. The time starts when the job enters the state,
   and again when the server records the merge of a review request.
3. It moves each `awaiting-approval` job whose recorded approvals meet every
   requirement to `queued`. This happens when an administrator turns
   `freshAuthEnabled` off, or when a default changes a requirement and the recorded
   approvals still meet it. Examples: a shorter window, or a higher count.
4. It dispatches each `queued` job whose wait ended. A job whose gate needs
   approval goes to `awaiting-approval`. A job whose plan is stale goes back to
   its plan phase. A job whose stack or workspace was deleted ends `failed`, and
   the `reason` says so. A restore of the stack or workspace does not bring the
   job back: start a new job. An apply job with a stored plan needs the decision of
   the gates first: a `deny` ends it `failed`, and with no decision it stays `queued`
   with the wait `plan-gates`. An `error`, open approvals and a `warn` that no person
   answered hold it in the same way. A job that still waits for a busy workspace, a change freeze
   or a manual lock stays `queued`. Its fields `wait` and `waitsFor` then show
   what holds it. The server updates these fields only when the reason or the
   holder changes. Each time a freeze stops dispatch, the server writes one
   audit entry with the outcome `denied` for that job. A long freeze can add
   many entries. For a busy workspace or a manual lock, the server writes an
   entry only when the reason or the holder changes. Dispatch clears both fields.

When a runner claims a phase that changes a unit, the server checks the change
freeze and the manual lock again. While one of them stops the phase, the job goes
back to `queued` with the `wait` value `frozen` or `locked`.

Each change that the schedule makes writes an audit entry. The subject of the
entry is `housekeeping:job-reconcile`, the principal kind is `service`, and the entry holds the
job ID. The reason starts with `job.reconcile:` and says why the schedule made
the change.

The server does not wait for the schedule when an approval or a confirmation opens the
last gate of a job. It then does the dispatch of step 3 for that job at once, with the same checks.
An entry that it writes has a reason that ends with
`an approval or confirmation opened the last gate`. Its changes name the last approval:
`approvedBy`, `approvedAt` and `gate`. A change freeze and approval defaults that the
server cannot read give a denied entry. So do a busy workspace or stack and a manual lock, when the reason or
the holder of the wait changes. If the job cannot dispatch, the schedule tries again. The answer to the approval shows the job before this dispatch,
so read the job again for its state.

A server with no durable store does not run the
schedule.

## The end of a destroy

A job with the operation `destroy` ends `succeeded` only when each step succeeded
and the current state of the stack or workspace holds no resource. The server
counts the resources at the end of the job. It does not count the stack resource of
Pulumi and the data sources of OpenTofu.

| At the end of the steps | `state` | `reason` |
| --- | --- | --- |
| The state holds no resource, or there is no state | `succeeded` | Not there |
| The state holds 3 resources | `failed` | `the destroy left 3 resources in the state` |
| The state holds no resource, but it records a create that did not finish | `failed` | `the server cannot confirm the destroy: the state records a create that did not finish` |
| The server cannot count the resources | `failed` | `the server cannot confirm the destroy: it cannot count the resources in the state` |
| The client encrypted the state, and the runner counts no resource | `succeeded` | `the runner counted 0 resources in the state, because the client encrypted it` |
| The client encrypted the state, and the runner counts 2 resources | `failed` | `the destroy left 2 resources in the state. The runner counted, because the client encrypted the state` |
| The client encrypted the state, and the runner counts another state | `failed` | `the server cannot confirm the destroy: the runner counted another state, not the current state` |

A create that did not finish is an operation that Pulumi started and that has no
result, for example after a crash of `pulumi up`. Its resource can exist. Look for
the resource in the cloud and delete it there. Then run
`pulumi refresh --clear-pending-creates` and start the destroy again.

When the state holds resources, read it to see which ones. Then start the destroy
again.

The server cannot count when the state is damaged, or when the stack or workspace does
not exist now.

The server cannot read a state that OpenTofu encrypted on the client. The step of the
destroy has the key, so the launcher counts the resources after it. The server uses this
count only for an encrypted state. The code of the repository runs beside this count, so
it can change it. That is why the reason says that the runner counted. When the launcher
sends no count, the job ends `failed`. The log of the step says why there is no count.
The launcher reads the state in the `dir` of the step and with its `env`, so do not
change the directory or the workspace in a script of the step.
To check such a workspace, run `tofu state list` with its key.

When the runner counted another state, the configuration of the job does not use the
state of the workspace. Look for a `cloud` block that is missing or that names another
workspace.

When the read of the state fails for another reason, the job does not end. The
launcher gets an error and can send the end of the phase again.

## The job document

| Field | Content |
| --- | --- |
| `id` | The job ID, which starts with `job-` |
| `namespace` | The name of the namespace |
| `unit` | `id` (the stable ID of the stack or workspace), `tool` (`Pulumi` or `OpenTofu`) and `name` (the name in its tool at the start). `deleted` is `true` only for a damaged job whose stack or workspace is deleted |
| `operation` | `plan`, `apply`, `destroy` or `refresh` |
| `executor` | `runner` or `write-back` |
| `state` | `queued`, `awaiting-approval`, `dispatched`, `running`, `canceling`, `awaiting-state`, `succeeded`, `failed`, `canceled`, `rejected`, `blocked` or `expired` |
| `changeHold` | On a read of one job, the time the hold opened (`openedAt`, RFC 3339) and the reason code (`reason`). Reason codes include `lease-ended`, `lease-lost-reported`, `step-not-ended`, `given-back`, `canceled`, `reconciled`, `restored`, `final-state-missing` and `final-state-refused`. The built-in stores return `null` if the job has no recorded open hold. Lists and writes omit this field. |
| `unstoredState` | On a read of one job, the recovery files of its changing steps, newest first. Each item has `attempt`, `invocation`, `step`, `result` (`kept` or `lost`), `reason` for a loss, `scope` (`whole-workspace`), `lastDurableVersion`, `size`, `sha256`, `limit` in bytes, `late`, `receivedAt` and optional `expiresAt` in RFC 3339. `expiringSoon` is true when the file is reconciled and its retention period ends within 30 days. `reconciledAt` is the time of the release that reconciled it. After a person stores a kept file, `stored` has `version`, `by` and `at`. Lists and writes omit this field. |
| `outcomeCode` | On a read of one job, `end-not-confirmed` when the job has an open change hold. The hold stays even if the server accepts a result later. |
| `outcome` | On a read of one job with an open hold, the result the server accepted for that attempt (`succeeded` or `failed`). Without a record of that result, the answer is `unknown`, even if a restore marked the job as failed. A failed job can still have changed resources. |
| `wait` | Why a queued job does not dispatch: `unit-busy`, `frozen`, `locked`, `change-hold`, `approval-defaults` or `plan-gates`. Or `git-host-budget`: a `dispatched` write-back job waits for its share of the calls to the Git host, and the server takes it again after the wait. Or `gates-unread`: the server cannot read the gates of the unit of a `dispatched` job. No runner gets the phase, and the server reads the gates again after the wait. For `git-host-budget`, see [the budget of the app](../guides/connect-github.md#the-budget-of-the-app). `approval-defaults` means that the server cannot read the approval defaults of the unit before the dispatch of a phase that changes. The job stays queued, and the server reads the defaults again at its next check. `plan-gates` means that no gate decision lets the apply of the stored plan start. The apply phase does not start. The `decision` of the apply phase names the decision record that says why. After a `warn` the job waits for a person who [starts the apply](#start-an-apply-after-a-warn). A start by a user of the development sign-in does not count on a production installation: cancel such a job. After `awaiting-approval` it waits, because the server cannot continue such a job yet. Cancel it, or change the program and start a new job. After an `error` the server asks the gates again after 10 minutes. With no `decision` it asks them at its next check. That does not help when the principal that started the job is deleted, disabled, replaced or an agent. It also does not help when the job names no credential that the gates know. `waitsFor` and the audit entry of the job then say so. Start a new job. The field is not there when nothing holds the job. |
| `waitsFor` | What holds the queued job. For `unit-busy` it is the ID of the job that holds the stack or workspace. For `change-hold` it is the ID of the job that caused the change hold. For `frozen` it is the ID of the change freeze. For `locked` it is `unit`, `collection` or `namespace`, the kind of the object with the manual lock. For `plan-gates` it is `starter` when the gates cannot get the principal that started the job, and `credential` when they do not know the credential of the start. The field is not there when nothing holds the job, or when the server does not know the holder yet. |
| `reason` | Why a job that ended did end, why a job that plans again did so, or why a dispatched job waits for its next try. For a `canceling` job, it says who canceled the job. It can also say that an approval default added a requirement. The next dispatch clears the reason for a new plan. |
| `location` | Where the program and the config of the stack or workspace are in git: `connection`, `repository`, `ref`, `directory` and `revision`. The field `revisionSource` says [how the server got the commit](#the-commit-of-a-job). The field `source` says where the effective location came from: `request`, `unit` or `namespace`. `namespace` means that the default connection of the namespace gave the connection. A stored `repository` that the server does not accept is answered empty, so the answer never holds credentials. |
| `pool` | The name of the runner pool of a runner job. A start request takes the same value. The field is not there when the pool no longer exists. It is not there when the pool belongs to another namespace. A `POST` that made the job cannot always read the pool. Then the answer is 201 with no `pool`. The server writes a warning with the job ID to its log. A `GET` that cannot read the pool answers 500. |
| `poolID` | The ID of the runner pool of a runner job. The field stays when the pool no longer exists. |
| `profiles` | The attached profiles of the job, in merge order. Each one has the ID of its `attachment`, and the `id`, the `name` and the `revision` of the profile. `imports` lists the other profile revisions that it reads. The server fixes the revisions when the job starts, and the names are the names at that time. The field is not there when the job has no profile. A holder of `job:read` sees these IDs, names and numbers also without `profile:read`. The field never holds a value of a profile. |
| `defaulted` | The values that the request did not give and that the server took by a rule. A `pool` comes from the only pool of the namespace that runs jobs. A `location` comes from the settings of the unit. The connection of a defaulted location can come from the default connection of the namespace. The list holds `pool` or `location`, in that order. The field is not there when the request gave every value. The server fixes the list when the job starts. A later change of the settings changes neither the values nor the list. |
| `requiredLabels` | The labels that a runner must have to claim a phase of the job, as the start request gave them. The field is always there. It is the empty object `{}` for a job that requires no label. |
| `execution` | Where the steps and the time limits of a runner job came from: `stepsOrigin`, `timeouts` and `timeoutsOrigin`. An origin has the `source` `default`, for the default of the tool, or `profile`. For a profile it also has `profile` (the ID), `revision` and `digest`. `timeouts` has the longest time for all steps of a phase, for example `{"plan": "1h0m0s"}`, and it is `{}` when no phase has a limit of its own. The limit counts from the start of the steps on a runner. A phase that another runner takes after a lost claim runs its steps again with a new limit. The launcher stops the running step at the limit, starts no other step, and the job fails. The start fixes these values. The field is not there for a write-back job. The [execution settings](unit-settings-api.md#execution-settings) of the unit give them. |
| `steps` | The steps of a runner job. Each step has `name`, `role`, `phase` and `changesResources`. |
| `phases` | The phases of the job, in order (see below) |
| `current` | The index of the phase that runs or runs next. It equals the number of phases after the last phase. |
| `startedBy`, `agent`, `agentMode` | Who started the job, and the agent that acted for them. A job token does not get these fields. See [Routes of a job token](../guides/job-token-routes.md) |
| `source` | Where the start came from: `api`, `agent`, `self-service`, `forge`, `schedule` or `trigger` |
| `breakGlass` | `reason` and `freeze`, when the job started through an active change freeze |
| `trigger` | `id` of the trigger that started the job, and `saver`, the subject of its last saver at the start. The field is not there when no trigger started the job. See the [triggers guide](../guides/run-triggers.md). |
| `writeBack` | For a write-back job: `delivery` (`review-request` or `direct-push`), `chosenBy` (`unit-settings`, or `request` for a job of Self-service), `files` and `editsPath`. Each file has its `path` and its `keys` in order. The field has no value of an edit. A job token does not get this field. |
| `notice` | In the answer to the start of a write-back only: the values go into git in plain text. A job token does not get this field. |
| `delivery` | The result of the deliver phase of a write-back job. `mergedAt` is the time at which a person merged the review request. See [The review request of a write-back](#the-review-request-of-a-write-back). |
| `cleanup` | What the server did with the branch of a write-back job that ended without success: `state`, `branch`, `reason` and `at`. The `state` is `closing` (the server starts to close the review request), `deleting`, `deleted`, `absent` (the Git host has no such branch) or `kept`. The `reason` tells why a branch stays, for example because a person pushed to it. The field is not there before the first result, and for a direct push. A job token does not get this field. |
| `push` | The result of a direct push that began, for an ended job with no `delivery`: `result` and `reason`, and for `not-made` also `cause` and `at`. The `result` is `not-made` (the server recorded that it made no commit) or `not-known` (no record tells if the commit is on the branch). For `not-known`, search the branch for the trailer in `reason`. The `cause` of `not-made` is `not-sent` (the server did not call the Git host for the commit) or `refused` (the Git host or its connection refused it). A job token does not get this field. |
| `closed` | The state version that ended a write-back job |
| `tokenLimit` | What the job token can do in the current phase. `actions` lists the actions on the unit of the job. `startupReads` lists the reads that the tool makes at its start for the organization of the job, for example `entitlement-set` (OpenTofu) and `user` and `default-organization` (the Pulumi CLI). The grants of the person who started the job and the [access limits](../guides/state-write-gates.md) still apply, and the field does not show them. The field is there only while the token can work: in the states `dispatched`, `running` and `canceling` of a runner job. A job that waits for an approval has no field, because its next phase has no token yet. |
| `verification` | Whether the state version came from a commit with the change of a write-back job: `pending`, `verified`, `unverified` or `unknown`, after the job closed. See [The verification of a write-back](#the-verification-of-a-write-back). |
| `verifiedBy` | For a `verified` job, the rule that answered: `delivered-commit`, `merge-commit` or `content` |
| `verificationReason` | For a `pending`, `unverified` or `unknown` job, the reason |
| `restored` | The mark of a restore on a job that had not ended in the backup. `restore` is the ID of the restore and `at` is its time. `stateInBackup` is the state of the job in the backup. `restore` is not there when the restore has no record. For a job whose change ran or had begun when the restore replaced the data, `live` gives its `state` at that time and the `step` that had begun. The `step` `commit` also has the `branch` of the commit. The result of that step is not known. A `live` with no `step` says that the job was in the phase of the change and had recorded no such step. The `live` state `unknown` says that the server could not read the record of the job. The field `restored` stays on a job that goes on after the restore, so it does not say that the restore ended the job. See [backup and restore](../guides/backup-restore-upgrade.md). |
| `version` | A number that grows with each change of the job record |
| `createdAt`, `updatedAt` | Times in RFC 3339 format |

The state `blocked` is a terminal state. The server sets it when the apply claim
of a runner job overlaps an accepted claim on the same workspace. A blocked job
calls no provider and does not start again. See
[Refused claims](../guides/refused-claims.md).

The `unit.name` field keeps the name from the start of the job. A rename does
not change it. To find the current stack or workspace, use `unit.id`. A rename
alone does not stop the dispatch of a queued job. The steps of the job also keep
the name from the start. The default steps of a Pulumi stack name the stack, so
they can fail after a rename: start a new job.

A step never shows its arguments or its variables. The document does not show
the idempotency key, the durable operation of a phase or
the item key of a plan or of a log.

### The verification of a write-back

The next state version of the stack or workspace closes a write-back job. The server
then asks the Git host if the commit of this state version has the change of the job. It
uses these rules in order, and the first rule that answers gives `verified`:

| `verifiedBy` | Rule |
| --- | --- |
| `delivered-commit` | The commit of the state version contains the commit of the job. |
| `merge-commit` | The commit of the state version contains the commit that the Git host made at the merge. This covers a squash and a rebase. |
| `content` | The files at the commit of the state version have the values of the edits. Other lines can differ. |

When no rule answers, the job is `unverified`. The job is `unknown` when the server
cannot find out:

- The Git host gives no answer, or the server cannot open the connection. The server
  tries again for more than one hour before it writes this result.
- The Git host cannot compare the commits, and the files do not have the edits.
- The server cannot read the files, for example because a file is too large or is now a
  link.
- The server cannot read the edits of the job.

`verificationReason` has the cause.

The tool reports the commit of the state version, so a person can make it wrong. Do not
use the verification as an access control. The Pulumi CLI reports the commit of its Git
checkout. The OpenTofu CLI reports no commit, so a job of a workspace is `unverified`
with the reason `the state version names no commit`.

The server does this as the principal `housekeeping:job-reconcile`, with the action
`job:reconcile`. Without this permission the job stays `pending`, and the audit log has
the denial. A later permission does not start the check again. Each result has an audit
entry with the rule or the reason.

A job can also stay `pending` after a restore of a backup from the time between the close
and the result, or when the store of the server fails at the last try. The change itself
is not at risk: `state` is `succeeded`. The job ended, so it holds no lock and no other
job waits for it. There is nothing to cancel. To check the change yourself, see
[the guide](../guides/unit-config-edits.md).

### Phases

| Field | Content |
| --- | --- |
| `kind` | `plan`, `apply` or `deliver` |
| `claims` | How many claims the phase had. A takeover adds one. |
| `executor` | The runner or the instance that holds or held the last claim |
| `refusals` | The claims that a runner refused, the oldest first: `runner`, `reason`, `at` and `othersFirstUntil`. The third refusal fails the phase. Until `othersFirstUntil`, all runners that refused the phase leave it to another runner. A refusal has no `othersFirstUntil` when no other runner could take the phase. A later refusal ends the time of the earlier ones. A new run of the plan phase, for a plan that is stale, starts with an empty list. A job token always gets an empty list for its own job. |
| `stateVersion` | The state version of the stack or workspace that a plan phase read |
| `steps` | The records of the steps that ran: `name`, `exitCode`, `startedAt`, `finishedAt`, `cleanupMode` and the metadata of the log (`id`, `version`, `size`, `closed`, `redacted`). The `cleanupMode` is `pid1`, `subreaper` or `process-group`: how the launcher ended the processes that the step left. A step that has not ended has no `cleanupMode`. Its `exitCode` is `null`: the step still runs, or its runner stopped before it reported the end. |
| `plan` | The metadata of the stored plan: `id`, `stateVersion`, `parts`, `createdAt`, `expiresAt` and `redactedAt`. A part has `kind`, `size`, `sha256` and `secret`. A later claim of a plan phase drops the plan of the earlier claim from the phase and stores its own plan. The audit entry `runner:claim` names the plan that the claim dropped. |
| `gates` | The gates in front of the phase: `type`, `name`, `filled`, `approvals`, `groups`, `users`, `machineIds`, [`machineEligibility`](../guides/approval-rules.md#read-the-eligibility-of-each-machine), `humansOnly` (when true), `unitOwners`, `allowSelf`, `bindPlan`, `freshAuthSeconds` (`null` for none) and `freshAuthEnforced`. A job token gets neither `machineIds` nor `machineEligibility` |
| `approvals` | The approvals and confirmations that the gates got: `gate`, `for`, `subject`, `machine` (true for an approval with an access token), `agent`, `verdict`, `comment` and `at` |
| `decision` | For an apply phase after a plan phase: the decision of the gates of `change.planned` for the stored plan. `record` is the ID of the decision record, `result` is `allow`, `warn`, `awaiting-approval`, `deny` or `error`, and `at` is the time. After an `error`, `nextEvaluationAt` is the first time at which the server asks the gates again. While the job waits for a person after a `warn`, `startAction` is the action that this person needs on the stack or workspace. After the start, `start` has the `subject`, the `principalID` and the time `at` of the start. The field is not there before the first decision. The read of one job also gives `gates`, each gate in `enforce` mode that matched or failed, and `cause`, why no gate decided. Each gate has `id`, `policy` (its scope and its ID), `version`, `outcome` and `failed`. Only a gate with a nonempty message has `message`. `unchecked` names each gate in `enforce` mode that did not match and could not check facts, because the server does not know them. Each entry has `id`, `policy`, `version` and `note`. Only callers with `namespace:read-gates` on the namespace get `gates`, `cause` and `unchecked`. The list of jobs never has these fields. An empty `gates` list means that no such gate exists in the record. With no `gates` field, the caller cannot read the gates, or the server cannot read the record. |
| `startedAt`, `finishedAt` | Times in RFC 3339 format. A field is not there until the event happened. |
| `earlierAttempts` | Earlier attempts of a plan phase, oldest first. The server records an attempt when it schedules a replan, even if the previous attempt was still queued. An attempt that never started has no `startedAt`, `finishedAt` or `plan`. A job token does not see it. An attempt has `executor`, `stateVersion`, `plan` (the ID of its plan), `startedAt`, `finishedAt`, `reason` (why the job planned again), `replacedAt` (when it did so), `claims` and `steps`. The stored plan can be gone after its retention ends. `claims` and `steps` are totals from the first attempt to the end of this one. The `steps` list of the phase holds the records of all attempts in order. If `steps` is 2 and then 4, the third and the fourth record belong to the second attempt. `proxyRecords` covers the connection records of all attempts. The other fields of the phase describe the attempt that goes on. Until its first claim, `executor` still names the runner of the attempt before. |

The document holds the metadata of plans and logs. It never holds their
content.
