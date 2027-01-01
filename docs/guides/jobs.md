# Jobs

A job runs a plan or an apply for one unit. The routes in this table act on a
job that exists already. Each route accepts a console session. All except the
confirmation of a start also accept an access token. An approval with an access
token counts only for a principal the requirement names. See
[Let a machine approve](approval-rules.md#let-a-machine-approve). A caller without `job:read`
on the unit gets the same 404 as for an unknown job.

To start a job that changes a config value in git, see
[Edit config values through the API](unit-config-edits.md).

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

| Route | Action | Object |
| --- | --- | --- |
| `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/approvals` | `job:approve` | the unit of the job |
| `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/cancel` | `job:cancel` | the unit of the job, or the namespace for a damaged job of a deleted unit |
| `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/confirmations` | the run action of the job operation | the unit of the job |
| `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/log-redactions` | `unit:redact` | the unit of the job |

A step can read its own job with the job token. See [Routes of a job
token](job-token-routes.md).

## Start a job on one commit

A job on a [Git host connection](connect-github.md) runs on one commit. The
server reads the commit of the `ref` when you start the job, so a later push
does not change the plan or the apply.

For example, plan workspace `net` in namespace `acme` on the `ci` pool.
Use a [runner in a jobs pool](runner-operator-guide.md) and the private
`access.header` file from that guide. Set `api` to your namespace URL.
Replace `github` with the connection ID and use the repository, branch and
directory of your workspace.

```sh
curl -q -sS -H @access.header -H "Content-Type: application/json" \
  -d '{"unit":{"tool":"opentofu","name":"net"},"operation":"plan","pool":"ci","location":{"connection":"github","repository":"acme/infra","ref":"main","directory":"net"}}' \
  "$api/jobs"
```

Copy `id` from the answer into the shell variable `job`. Read the job:

```sh
curl -q -sS -H @access.header "$api/jobs/$job"
```

Compare `location.revision` with the commit you expect. For the branch
`main`, `location.revisionSource` is `branch`. To plan an exact commit, add
`revision` with the full commit ID to `location` in the start request. The
server confirms that the commit exists. It does not confirm whether the commit
belongs to the branch.

If the start fails, change the request and run the first command again.

| Answer | What to do |
| --- | --- |
| 422 with the code `job.ref-not-found` | Name a `ref` and a `repository` that exist, and give the connection access to the repository. |
| 503 with the code `job.source-unavailable` | Wait for the time in the header `Retry-After`, and start the job again. |
| 503 with the code `job.source-filter-unavailable` | Retry when the server can read the source filter of the namespace. |
| 429 with the code `job.source-limit` | Too many starts made no job. Change the location, wait for the time in the header `Retry-After`, and start the job again. |
| 403 with the code `access.denied` | The namespace must be able to use the connection, and you need `unit:define-steps`. |

[The commit of a job](../reference/jobs-api.md#the-commit-of-a-job) has the
rules.

## Cancel a job

See [Cancel a job](job-cancel.md) for the full procedure.

Send a body with an optional `reason`. The server writes the reason to the
audit log with the name of the caller.

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X POST -H @- -H "Content-Type: application/json" \
  -d '{"reason":"wrong branch"}' \
  "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/cancel"
```

A job that is canceling already stays as it is, and the call writes no second
entry. A job that ended, or whose change is in git for good, answers 409 with
the code `job.wrong-state`. The confirm and the redact routes answer the same
code for a job or a log that is in the wrong state. To see the
state of the job, run:

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}"
```

A caller with `job:read` but without `job:cancel` gets 403 with the code
`access.denied`, and the server records the denial.

## Damaged jobs

A damaged job is a stored job row that this version of the server cannot
read: the body of the row does not decode. The server never dispatches,
expires or closes a damaged job. It stays as it is until a person cancels it.

| Route | Answer for a damaged job |
| --- | --- |
| `GET .../jobs` | The job is not in `jobs`. The list `damagedJobs.rows` holds the damaged rows that the page read, for units that the caller may list, and the field `damaged` counts them. A row that sits between the jobs of two pages can be in the list of both. |
| `GET .../jobs/{job_id}` and `GET .../jobs/{job_id}/logs/{phase}` | 409 with the code `job.damaged`. |
| `POST .../jobs/{job_id}/approvals`, `confirmations` and `log-redactions` | 409 with the code `job.damaged`. |
| `POST .../jobs/{job_id}/cancel` | Cancels the job. See below. |

The 409 has the same text each time. The text names the cancel route. It holds
no content of the row. The field `errorArgs.unit` names the stack or workspace
of the job, with `id`, `tool` and `name`. The field `errorArgs.state` has the
state of the row. It is absent when this version of the server does not know the
state. Both values come from the columns of the row and from the inventory, never
from the body. A client can use the unit to find if the caller has `job:cancel`.

For a job of a deleted stack or workspace, the object of each action is the
namespace. The field `errorArgs.unit` then has the `id` and `"deleted": true`, and
`tool` and `name` are empty. A caller without `job:read` on that object, a damaged job of
another namespace, and a damaged job whose unit ID is not valid get the
same 404 as for an unknown job, so these answers never tell that the row
exists.

Each entry of `damagedJobs.rows` has the job ID (`id`), the kind of the damage
(`reason`, for example `the body is not JSON`), the state of the row (`state`)
and its stack or workspace (`unit`, with `id`, `tool` and `name`). The values
come from the columns of the row and from the inventory, never from the body.
When the stack or workspace is deleted, `unit` has its `id` and
`"deleted": true`, and `tool` and `name` are empty.
To find the damaged jobs of a namespace:

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- \
  "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs" | jq '.damagedJobs.rows'
```

When the artifact sweep skips a damaged row, the server log has the message
"sweep job artifact blobs skipped a damaged job row" with the job ID.

To cancel a damaged job, send the same request as for any job, with the `id`
from `damagedJobs.rows`:

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X POST -H @- -H "Content-Type: application/json" \
  -d '{"reason":"damaged"}' \
  "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/cancel"
```

The server finds the unit of the job from the unit ID column of the row, not
from the body. The caller needs `job:read` and `job:cancel` on that unit. A
row whose unit ID is not valid, a row of another namespace, and a
caller without `job:read` get the same 404 as for an unknown job.

You can also cancel a damaged job after the stack or workspace was deleted or
purged. The caller then needs `job:read` and `job:cancel` on the whole
namespace. A grant on the deleted stack does not count, and a new stack with
the same name does not change this. The access limits of the deleted stack or
workspace still hold. After a purge, a limit has no facts to read. So for a
purged one, each access limit of the installation, of the namespace or of a
collection in it refuses the cancel, and the server answers 403. This is so for
a break-glass session too. Delete the limit, cancel the job, and add the limit
again. If somebody restores the stack or workspace at the same time, the server
answers 409: send the request again. The answer has `"deleted": true` in `unit`.
The audit entry names the namespace, and its change `deletedUnit` has the ID of
the stack or workspace.

The server changes the state of the row to `failed` and writes the audit entry
`job:cancel` with the name and the reason of the caller, the change `damaged`
and the change `state`. The state is not `canceled`: that state says that nothing
changed, and the server cannot read which steps of this job began. Read the state
of the stack or workspace before you start a new job. If a runner still runs a
step of this job, wait until the step stops: the server ends no durable operation
for the row. The answer holds the ID, the unit, the state `failed` and the `reason`,
which says the same. It holds no other stored value, because the server cannot
read the body of the row.

A second cancel of the same job answers 409 with the code `job.wrong-state`.
If the row was repaired while the server canceled it, the answer is 409 with
the code `job.conflict`. Send the request again.

## Read what a job will change

Read the plan before you approve it. This version starts plan jobs only, and a
plan job waits for no approval.

You need `namespace:read`, `job:read` and `job:read-plans`. The role `planner` holds
them. Set `DUSTPAN_ADMIN_TOKEN` to an access token with these permissions, then run the
command. The token does not need to be the token of an administrator.

```sh
DUSTPAN_ADMIN_TOKEN="$TOKEN" opendustpan job plan --server "$SERVER" --namespace acme <job_id>
```

The command prints the changes that need attention first, each with the mark `!`:

```text
Plan pln-0123456789abcdefghij of job job-0123456789abcdefghij (OpenTofu)
Created: 2026-12-21T10:00:00Z
Expires: 2027-01-20T10:00:00Z
State version: sv-0123456789abcdefghij
SHA-256 of the readable plan: 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08
SHA-256 of the plan to apply: 60303ae22b998861bce3b28f33eec1be758a213c86c93c076dbe9f558c11c752

! replace aws_instance.web (type aws_instance, delete-first)
    /id: "i-0123" -> (unknown until the apply)
    values of this change that are unknown until the apply: 1

  update aws_db_instance.main (type aws_db_instance)
    /password: (masked: sensitive) -> (masked: sensitive)

End of plan pln-0123456789abcdefghij
Changes: 1 replace, 1 update
Changes that need attention: 1
Values that are unknown until the apply: 1
Outputs that change (not listed): 0
Resources with drift (not listed): 0
```

The command compares the changes with the counts on the last lines. When they
do not match, it prints no plan. Run it again then.

A create, an update or a read has no mark `!`, unless it also moves or imports a
resource. Each other change has it. `Expires` is the end of the storage time. You can
approve a plan in its first 24 hours only.

| Text | Meaning |
| --- | --- |
| `(masked: sensitive)` | The value is a secret, or it holds a copy of one. To see it, use the reveal below. |
| `(masked: unclassified)` | The server cannot tell if the value is a secret. The reveal shows it when the plan holds it. |
| `(masked: not-stored)` | The plan does not hold the value, so nobody can see it. It can also be unknown. |
| `(unknown until the apply)` | The tool knows the value only after the apply. |
| `(a part is unknown until the apply, and the plan holds the other part)` | Nothing here is masked, but the summary cannot compare the two sides part by part. This occurs, for example, when a text becomes an object. The summary does not show the part that the plan holds, and the reveal does not show it either. |
| `(unknown until the apply, and masked: sensitive)` | The tool knows the value only after the apply, and one side of the change is or holds a secret. The reveal shows nothing more. The reason can also be `unclassified`. |
| `(masked: sensitive, and a part is unknown until the apply)` | The plan holds one part of the value, and the tool knows the other part only after the apply. The reveal shows the part that the plan holds when the change changes that part. [The jobs API](../reference/jobs-api.md) lists the exceptions. The reason can also be `unclassified`. |
| `(no value)` | The value does not exist on this side. |
| `(too large to show: 20000 bytes)` | The value is larger than 16 KiB. No answer shows it, and the reveal does not show it either. |
| `(the whole resource)` | The value is the resource, and not one of its fields. |
| `also imports` | The tool also takes a resource that exists into its state. |
| `old copy` | The change is about a copy that a failed replacement left behind. |
| `values that are not listed` | A change lists at most 200 values. This counts the others. |
| `drift` | The resource changed outside the tool. The command counts such resources only. |

The text of a plan comes from the runner, so the command prints it as ASCII. A
space shows as `\u0020` in a value and as `\x20` in a name, and other letters show as
escapes too. An address or a path with an unusual character is in quotes. The
command shows 200 characters of a long value, from the first difference of its
two sides, and tells how many it leaves out.

With `--output json`, the command prints the fields of the API with all of the
changes, and it does not cut a value. The API gives the same summary in pages. Send
`nextPageToken` as `pageToken` until an answer has no `nextPageToken`:

```sh
url="$SERVER/api/dustpan/v1/namespaces/acme/jobs/<job_id>/plan/summary"
page=
while :; do
  body=$(printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -fsS -G -H @- -d pageSize=200 \
    ${page:+--data-urlencode "pageToken=$page"} "$url") ||
    { page=failed; break; }
  printf '%s\n' "$body" | jq -ac '.changes[] | [.needsAttention, .kind, .address]' &&
    page=$(printf '%s\n' "$body" |
      jq -er 'if .changes then .nextPageToken // "" else error("no plan") end') ||
    page=failed
  case $page in "" | failed) break ;; esac
done
[ -z "$page" ] || { echo "The plan is not complete. Start again." >&2; false; }
```

The option `-a` of `jq` prints ASCII only. Keep it, because the text of a plan can
hold characters that change what your terminal shows. For an approval, use the
command `job plan`: it also compares the changes with the counts.

The [jobs API reference](../reference/jobs-api.md#read-what-a-job-will-change) lists
each field and each error.

To see the masked values, you also need `unit:read-secrets`. The command cannot show
them, so use the API. Send the plan ID from `planBinding.plan` of the summary. Each page
writes one entry to the audit log:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -fsS -X POST -H @- \
  -d '{"plan":"<plan_id>"}' \
  "$SERVER/api/dustpan/v1/namespaces/acme/jobs/<job_id>/plan/reveal" | jq -a .
```

With the setting `freshAuthEnabled` on, an access token cannot see the values. Use a
console session with a [fresh sign-in](../reference/jobs-api.md#read-the-plain-values).

## Approve a job

To approve the plan that you read, copy `planBinding` from the answer of
`job plan --output json` or of the summary. If the job has another plan by then, the server
refuses the approval:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X POST -H @- -H "Content-Type: application/json" \
  -d '{"verdict":"approve","planBinding":{"plan":"<plan>","displaySha256":"<displaySha256>","applySha256":"<applySha256>","stateVersion":"<stateVersion>"}}' \
  "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/approvals"
```

Send a JSON body with these fields:

| Field | Meaning |
| --- | --- |
| `verdict` | Required. `approve` or `reject`. |
| `planBinding` | The plan that the caller saw: `plan`, `displaySha256`, `applySha256` and `stateVersion`. Each text holds at most 128 bytes. A rejection needs no binding. |
| `comment` | An optional comment. It follows the rules of an audit reason. |

A body with a missing or unknown `verdict`, or with a value that is not valid,
answers 422 with the code `job.invalid`. The approval routes answer these
codes for a job that exists:

| Status | Code | Cause |
| --- | --- | --- |
| `409` | `job.finished` | The job ended already. |
| `409` | `job.not-awaiting-approval` | The job waits for no approval. |
| `409` | `job.plan-changed` | The plan of the body is not the stored plan. |
| `409` | `job.plan-stale` | The stored plan is too old, or was redacted. |
| `409` | `job.already-approved` | The caller approved this phase already. |
| `403` | `mfa.fresh-step-required` | The approval needs a newer fresh step. The step of the caller is too old for each gate, or there is none. |
| `403` | `job.no-requirement` | No requirement of the phase accepts the caller. No requirement names the person or a group of the person. For an access token, no requirement names the principal in `machineIds` or the requirement has `humansOnly` set to true. The message names the requirements. |

`GET .../jobs/{job_id}` lists the gates of each phase. Each gate has these
fields, in addition to `type` and `approvals`:

| Field | Meaning |
| --- | --- |
| `name` | The name of the requirement of the gate, for example `default` or `default/namespace/acme`. |
| `freshAuthSeconds` | The age that the fresh step of an approver must not exceed. It is `null` for a gate that needs no step. |
| `freshAuthEnforced` | `true` when the gate has a window and the setting `freshAuthEnabled` is on. |
| `filled` | The number of places of the gate that the approvals fill. One person fills one place of one gate. |

Each approval has the field `for`: the names of the gates that the approval can
fill. They are the gates that held the approver, and whose window the fresh step of
the approver met, when the approver signed.
An approval with no `for` fills no place. The job runs when `filled` equals
`approvals` for every gate.

See [approval rules](approval-rules.md) for the rules that open a gate.

## Confirm a job

A job that waits at a confirmation gate continues after one confirmation. The
caller needs the run action for the operation of the job. Send a JSON body
with the field `verdict`, `approve` or `reject`. A body with no `verdict`, for
example `{}`, answers 422 with the code `job.invalid`. A rejection needs no
`planBinding`. A job that does not wait at a confirmation gate, and a job that
ended, answers 409 with the code `job.wrong-state`.

Only the person who started the job can confirm or reject it. A verdict from
another person answers 403 with the code `access.denied`, also when that person
holds `job:cancel`, and the audit log records the refusal. To stop the job of
another person, use the cancel route with `job:cancel`.

## Redact a log

The `log-redactions` route needs `unit:redact` on the unit. The built-in
`admin` role holds that action. The `viewer`, `planner`, `writer` and
`maintainer` roles do not. Send a JSON body with these fields:

| Field | Meaning |
| --- | --- |
| `version` | Required. The ID of the log version, 1 to 64 bytes. |
| `substitutions` | Required. 1 to 100 objects, each with a `match` of 1 to 4096 bytes. |
| `reason` | Required. The reason, 1 to 1000 characters of plain text. |

The route replaces each match with the text `[redacted]` in a new log version.
Matches that overlap in the log get one `[redacted]` together, and no part of
them stays. For example, the matches `abc` and `cdef` make `k=[redacted];` from
`k=abcdef;`. Matches that only touch get one `[redacted]` each.
The server never keeps the text of a match.

A match is UTF-8 text. JSON cannot hold a byte that is not valid UTF-8, so a
body with such a byte, or with a lone surrogate escape such as `\ud800`, gets
400 with the code `request.body-invalid`. A control character in a log line
is a valid match: send it as a `\u00XX` escape. The body limit of the route is
2,475,380 bytes. It holds each field at its limit with each byte or character
as an escape. A larger body gets 413 with the code `request.body-too-large`.

### Read the version ID

Each step of a phase has a `log` object. Its `id` is the ID of the current log
version. The ID starts with `jlv-`. Read the job and copy the `id` of the log
that holds the text:

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}"
```

An old log version shows under `earlier` of the step, with `redacted` as
`true`. Redact the newer version in `log`, not the old one in `earlier`.

### Redact

Send the ID as `version`. Each `match` is the exact text to replace:

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X POST -H @- -H "Content-Type: application/json" \
  -d '{"version":"jlv-abc123","substitutions":[{"match":"s3cr3t-value"}],"reason":"a key in the log"}' \
  "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/log-redactions"
```

The answer has these fields:

| Field | Meaning |
| --- | --- |
| `log` | The new log version, with its `id` and `version`. |
| `redactedVersion` | The ID of the log version that you redacted. |
| `matches` | The number of places that the server replaced. Matches that overlap count as one place. |

With this answer, the server replaced each text that you sent, in every place.
The new version can still hold a text that is part of the marker `[redacted]`,
for example when you send `red` or `[redacted]` as the match. It can also hold
a text that a marker makes together with the text next to it, for example `]x`.

### Read the log

Read the log of the phase, `plan`, `apply` or `deliver`. The new version
shows `[redacted]` in each place that the server replaced:

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/logs/plan"
```

### Read the audit entry

The redaction writes one audit entry with the action `unit:redact`. The entry
holds the caller, the reason, the job, the old and the new log version, and
`matches`. It never holds the text of a match. The caller needs
`namespace:read-audit` on the namespace:

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SERVER/api/audit/entries?organization={namespace}&pageSize=10"
```

### What stays

- The server refuses to show the old log version. It does not delete the
  encrypted bytes yet. The old log version and its encrypted key stay in the
  blob store, and in each backup that holds them.
- A person who can read the blob store or a backup, and who has the
  key-encryption key, can still open the old log version.
- A restore of a backup from before the redaction redacts the log version again.
  See [Purged and redacted content after a restore](backup-restore-upgrade.md#purged-and-redacted-content-after-a-restore).
- The sealed blobs and the wrapped key stay in each backup from before the
  redaction until you delete that backup. A person who has the backup and the
  key-encryption key can read the old text.
- The text can stay in a place that the server does not control, for example
  in a copy that a runner or a person made.
- Rotate each secret that was in the log.

A log that an earlier build redacted can stop each backup with the error
`backup data is corrupt: blob "…/log/jlv-…" holds N bytes, the SQL data names M`.
Redact the current version of that log one more time.
Send `[redacted]` as the match. The text of the log does not change.
The job ID and the log version are in the key of the blob.

### Errors

The server answers in this order:

1. An unknown job, or a caller without `job:read` on the stack or workspace, answers 404.
2. A body that is not valid answers 400, for example a missing `reason`, a
   missing `version` or an empty `substitutions` list.
3. A version that the job does not hold answers 404 with the code
   `job.not-found`. Read the job again with the first command above and copy
   the `id` of the log.
4. An old version under `earlier` with `redacted` set to `true` answers 409 with
   the code `job.wrong-state`. Read the job again with the first command above
   and redact the newer version in `log`.
5. A server with no store for job logs answers 422 with the code
   `job.unsupported`. It writes nothing.
6. A `match` that is not in the log answers 400 with the code
   `job.log-match-not-found`. The error names the position of the substitution,
   for example "substitution 2 of 2", and never its text. The log does not
   change, also when other matches are in it. Read the log again and send only
   text that it holds.
   A caller with no `job:read-logs` on the unit gets the code `job.invalid`
   and no positions, because the positions tell which texts the log holds. That
   caller gets the same answer when the new text of the log is too large.
7. An error 500 can leave a new version while the old version stays readable.
   The new version shows in `log`, and the old one shows under `earlier` with
   `redacted` as `false`. Send the same request again to finish the redaction.
8. If you send other matches for the old version after such an error, the server
   redacts the old version and answers 409 with the code
   `job.log-other-redaction`. It does not replace your matches in the new
   version. Read the log again, choose the text from what it shows now, and send
   a new redaction for the version in
   `log`. For example, when the first request replaced `abc` and you want to
   replace `abcdef`, the log shows `[redacted]def`. Send that text.

## How long plans and logs stay

Each stored plan and each log version records the end of its retention period
when the server makes it. Two settings of the server give the period:

| Setting | What it covers | Default |
| --- | --- | --- |
| `plan-retention` | Stored plans | `9600h` (400 days) |
| `job-log-retention` | Log versions | `9600h` (400 days) |

Read the effective value and its source with the
[settings API](../reference/settings-api.md). A change applies to later plans and
logs only.

Each 10 minutes, the server looks for plans and log versions whose period ended,
and redacts them. After that, the server refuses to show the content. The job, its
phases and its approvals stay.

- A plan stays until its job ends, also when its period ended before that.
- One run tries at most 1000 items. The next run goes on after them.
- Each redaction writes one audit entry with the action `unit:redact`, the subject
  `housekeeping:history-retention` and the reason `retention period ended`.
- A run that finds an item writes one log line with the counts `plans`, `logs`,
  `skipped` and `failed`. Each item that fails also writes a warning.
- When the server may not redact the items of a stack or workspace, it writes one
  denied entry for it in each run, and goes on with the others. After more than 10
  refusals in a namespace, the run goes to the next namespace. The cause can be a
  grant that `housekeeping:history-retention` lost.

**The retention does not work in a namespace with an active IP allowlist.** The
server has no client address for its own runs, so the allowlist refuses them. The
plans and logs of that namespace stay readable after their period. The denied
entries and the count `failed` show it. There is no manual way to redact a plan or
a job proxy log. The server redacts the items after you turn the list off.

The redaction does not delete the encrypted bytes yet. The points in
[What stays](#what-stays) apply. After a restore of an old backup, the server
redacts the expired plans and logs again in its next runs.
