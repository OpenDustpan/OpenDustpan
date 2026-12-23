# Jobs

A job runs a plan or an apply for one unit. The routes of this table act on a
job that exists already. Each route needs an access token. A caller without `job:read`
on the unit gets the same 404 as for an unknown job.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

| Route | Action | Object |
| --- | --- | --- |
| `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/approvals` | `job:approve` | the unit of the job |
| `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/cancel` | `job:cancel` | the unit of the job |
| `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/confirmations` | the run action of the job operation | the unit of the job |
| `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/log-redactions` | `unit:redact` | the unit of the job |

## Start a job on one commit

A job on a [Git host connection](connect-github.md) runs on one commit. The
server reads the commit of the `ref` when you start the job, so a later push
does not change the plan or the apply.

Start a plan. Replace `github` with the ID of your connection:

```
curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"unit":{"tool":"opentofu","name":"net"},"operation":"plan","location":{"connection":"github","repository":"acme/infra","ref":"main","directory":"net"}}' \
  "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs"
```

Read the job. The field `location.revision` is the commit, and
`location.revisionSource` is `branch`. To run on another commit, add
`"revision"` with the full commit ID to the location.

| Answer | What to do |
| --- | --- |
| 422 with the code `job.ref-not-found` | Name a `ref` and a `repository` that exist, and give the connection access to the repository. |
| 503 with the code `job.source-unavailable` | Wait for the time in the header `Retry-After`, and start the job again. |
| 429 with the code `job.source-limit` | Too many starts made no job. Change the location, wait for the time in the header `Retry-After`, and start the job again. |
| 403 with the code `access.denied` | The namespace must be able to use the connection, and you need `unit:define-steps`. |

[The commit of a job](../reference/jobs-api.md#the-commit-of-a-job) has the
rules.

## Cancel a job

See [Cancel a job](job-cancel.md) for the full procedure.

Send a body with an optional `reason`. The server writes the reason to the
audit log with the name of the caller.

```
curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"reason":"wrong branch"}' \
  "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/cancel"
```

A job that is canceling already stays as it is, and the call writes no second
entry. A job that ended, or whose change is in git for good, answers 409 with
the code `job.wrong-state`. The confirm and the redact routes answer the same
code for a job or a log that is in the wrong state. To see the
state of the job, run:

```
curl -H "Authorization: Bearer $TOKEN" "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}"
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
no content of the row. A caller without `job:read` on the unit of the job, a damaged job of
another namespace, and a damaged job whose unit the server cannot find get the
same 404 as for an unknown job, so these answers never tell that the row
exists.

Each entry of `damagedJobs.rows` has the job ID (`id`), the kind of the damage
(`reason`, for example `the body is not JSON`), the state of the row (`state`)
and its stack or workspace (`unit`, with `id`, `tool` and `name`). The values
come from the columns of the row and from the inventory, never from the body.
To find the damaged jobs of a namespace:

```
curl -H "Authorization: Bearer $TOKEN" \
  "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs" | jq '.damagedJobs.rows'
```

When the artifact sweep skips a damaged row, the server log has the message
"sweep job artifact blobs skipped a damaged job row" with the job ID.

To cancel a damaged job, send the same request as for any job, with the `id`
from `damagedJobs.rows`:

```
curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"reason":"damaged"}' \
  "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/cancel"
```

The server finds the unit of the job from the unit ID column of the row, not
from the body. The caller needs `job:read` and `job:cancel` on that unit. A
row whose unit the server cannot find, a row of another namespace, and a
caller without `job:read` get the same 404 as for an unknown job. The server
changes the state of the row to `canceled` and writes the audit entry
`job:cancel` with the reason of the caller and the change `damaged`. It ends no
durable operation for the row. The answer holds the ID, the unit and the state
`canceled`. It holds no other stored value, because the server cannot read the
body of the row.

A second cancel of the same job answers 409 with the code `job.wrong-state`.
If the row was repaired while the server canceled it, the answer is 409 with
the code `job.conflict`. Send the request again.

## Read what a job will change

Read the plan before you approve it. You need `job:read-plans` on the stack or
workspace:

```sh
curl -H "Authorization: token $OPENDUSTPAN_ACCESS_TOKEN" \
  "$OPENDUSTPAN_URL/api/dustpan/v1/namespaces/acme/jobs/<job_id>/plan/summary"
```

Look at the changes with `"needsAttention": true` first. A value with
`"state": "masked"` is hidden, and `reason` tells why. The
[jobs API reference](../reference/jobs-api.md#read-what-a-job-will-change) lists
each field and each error.

## Approve a job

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
| `403` | `job.no-requirement` | The caller is a member of no group of any requirement of the phase. The message names the requirements. |

`GET .../jobs/{job_id}` lists the gates of each phase. Each gate has these
fields, in addition to `type` and `approvals`:

| Field | Meaning |
| --- | --- |
| `name` | The name of the requirement of the gate, for example `default` or `default/namespace/acme`. |
| `filled` | The number of places of the gate that the approvals fill. One person fills one place of one gate. |

Each approval has the field `for`: the names of the gates that the approval can
fill. They are the gates whose groups held the approver when the approver signed.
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
curl -H "Authorization: Bearer $TOKEN" "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}"
```

An old log version shows under `earlier` of the step, with `redacted` as
`true`. Redact the newer version in `log`, not the old one in `earlier`.

### Redact

Send the ID as `version`. Each `match` is the exact text to replace:

```
curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"version":"jlv-abc123","substitutions":[{"match":"s3cr3t-value"}],"reason":"a key in the log"}' \
  "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/log-redactions"
```

The answer has these fields:

| Field | Meaning |
| --- | --- |
| `log` | The new log version, with its `id` and `version`. |
| `redactedVersion` | The ID of the log version that you redacted. |
| `matches` | The number of matches that the server replaced. |

### Read the log

Read the log of the phase, `plan`, `apply` or `deliver`. The new version
shows `[redacted]` where each match was:

```
curl -H "Authorization: Bearer $TOKEN" "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/logs/plan"
```

### Read the audit entry

The redaction writes one audit entry with the action `unit:redact`. The entry
holds the caller, the reason, the job, the old and the new log version, and
`matches`. It never holds the text of a match. The caller needs
`namespace:read-audit` on the namespace:

```
curl -H "Authorization: Bearer $TOKEN" "$SERVER/api/audit/entries?organization={namespace}&pageSize=10"
```

### What stays

- The server shreds the key of the old log version at once. The sealed blobs of
  that version cannot be read from then on.
- A separate shred operation removes the sealed blobs later. Until it runs,
  each shred target stays `pending`.
- The text can stay in a place that the server does not control, for example
  in a copy that a runner or a person made. Rotate a secret that was in the log.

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
