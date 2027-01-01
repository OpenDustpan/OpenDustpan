# Triggers API

A trigger is a rule of one stack or workspace that starts a plan of it. The
triggers API saves, reads, lists, replaces and deletes triggers, and fires one by
hand. The [triggers guide](../guides/run-triggers.md) explains the kinds, the last
saver and the checks.

## Paths

The paths of the API start with `/api/dustpan/v1`. Each path in this page is
relative to that prefix. The caller signs in as for the other APIs, with an
access token or a console session. `{unit_id}` is the stable ID of the stack or
workspace.

| Method and path | Actions | Answer |
| --- | --- | --- |
| `GET /namespaces/{namespace}/units/{unit_id}/triggers` | `namespace:read`, `unit:read` | The triggers of the unit, ordered by ID |
| `POST /namespaces/{namespace}/units/{unit_id}/triggers` | `namespace:read`, `unit:read`, `unit:manage`, `unit:run-plan` | The new trigger, with status 201 |
| `GET /namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}` | `namespace:read`, `unit:read` | One trigger |
| `PUT /namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}` | `namespace:read`, `unit:read`, `unit:manage`, `unit:run-plan` | The replaced trigger |
| `DELETE /namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}` | `namespace:read`, `unit:read`, `unit:manage` | Status 204 |
| `POST /namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}/fire` | `namespace:read`, `unit:read`, `unit:run-plan` | The new job, with status 201 |

The server serves these routes only when it has the stores of the job service
(see the [jobs API](jobs-api.md)) and the principal records.

The server checks the actions in this order. A caller who lacks `namespace:read`
or `unit:read` gets 404, the same answer as for an object that does not exist.
This holds for a namespace or a stack or workspace that does not exist, a unit
of another namespace than the path, a deleted unit, a trigger that does not exist
or belongs to another unit, and an ID that is not valid. A caller who lacks
another action gets 403. A `follows` trigger needs `unit:read` on its source too.

Only the fire route takes an `Idempotency-Key` header. It holds 1 to 255
printable ASCII characters. A key that starts with the prefix `drift-` is not
valid: the fire route answers 400 with `request.idempotency-key-invalid`. Two
fires by one person with one key give one job,
also in two different minutes. The answer does not carry the header
`Idempotent-Replayed`. A write to any other route with the header fails with 400
and the code `request.idempotency-key-unsupported`.

## The trigger document

| Field | Content |
| --- | --- |
| `id` | The trigger ID, which starts with `trg-` |
| `namespace` | The name of the namespace |
| `unit` | `id` (the stable ID), `tool` (`Pulumi` or `OpenTofu`) and `name` of the unit that the trigger starts |
| `kind` | `review-request-push`, `schedule` or `follows` |
| `frequency` | For `schedule`: `preset` or `cron`, and `expression`. `expression` is the five-field cron expression, in UTC, that the schedule runs at. For a preset, the minute and the hour come from an offset that the unit ID sets, so they can differ between units. A cron answer repeats the `cron` value in `expression`. |
| `source` | For `follows`: `id`, `tool` and `name` of the source unit. `name` is empty when the inventory no longer knows the unit, or when you do not hold `unit:read` on the source. |
| `paths` | For `review-request-push`: the paths in the repository that the trigger watches, 1 to 64 patterns. A trigger with no paths of its own shows the working directory of the unit. |
| `pathsOrigin` | For `review-request-push`: the source of `paths`. `trigger`: the trigger sets them. `unit`: the directory of the [unit settings](unit-settings-api.md). `built-in-default`: no directory is set, and the path is `.`, the root of the repository. |
| `enabled` | `false` for a trigger that starts nothing |
| `lastSaver` | The subject of the person who saved the trigger last |
| `deliveryHidden` | Only in the answer to the GET of one `follows` trigger: `true` when the server found no proof that you can read the source. You do not hold `unit:read` on it, it no longer exists, or the server could not do the check. The answer does not tell which one. The server omits the field in all other cases. The field does not tell you if a delivery exists. |
| `runAsPrincipal` | Stable ID of the selected service principal. The server omits it if the trigger has no service or you lack `principal:manage-tokens` on it. |
| `needsNewSave` | `true` when the last saver no longer holds the actions of a start, or no longer holds `unit:read` on the source of a `follows` trigger. Also `true` when the source of a `follows` trigger no longer exists. Such a trigger starts no plan. Save the trigger again. |

## Save and replace

The body is one JSON object of at most 32 KiB with the fields `kind`,
`frequency`, `source`, `paths`, `runAsPrincipal` and `enabled`. A field that is not in the list fails the
request with 400. A body cannot set the unit or the last saver.

| Field | Content |
| --- | --- |
| `kind` | Required. `review-request-push`, `schedule` or `follows` |
| `frequency` | `schedule` only: `preset` (`hourly`, `every-6-hours`, `daily` or `weekly`) or `cron` |
| `source` | `follows` only: `{"id": "<unit ID>"}`, a unit of the same namespace |
| `paths` | Optional, for `review-request-push` only: at most 64 patterns of at most 255 bytes each. With no list or an empty list, the trigger watches the working directory of the unit. The [guide](../guides/run-triggers.md#the-paths-of-a-push-trigger) gives the rules of a pattern. |
| `runAsPrincipal` | For `follows` and `schedule`. The stable ID of an enabled service principal in the same namespace. You need permission to issue a service token for it. |
| `enabled` | Optional, default `true` |

If you omit `runAsPrincipal` on creation, the trigger has no automatic identity.
Supply the ID on each replacement of a trigger that has one. The server
checks your authority again. A missing or unavailable selection on a bound
trigger returns 403. The server does not start automatic follows or schedule
plans yet, even with a selection. A manual fire still uses the caller.

A replace keeps the unit and the kind of the trigger. A body for another unit
or another kind fails with 400 and the code `trigger.invalid`.

## Fire

The optional body has `reason` (at most 200 characters) and `location`
(`repository`, `ref`, and optionally `connection`, `directory` and `revision`).
With a `connection`, the server
[fixes the commit](jobs-api.md#the-commit-of-a-job) at the start of the job.
The answer is `{"job": {"id": "job-..."}}` and a `Location` header with the path
of the job.

The server writes a denied audit entry for each fire that a permission, a
policy, a gate, a freeze, a limit or a missing runner pool refuses. It writes one also for a
ref that does not exist, for a Git host that does not give the commit and for a
`repository` that is not valid, such as a URL with credentials. The entry has the
same reason as the entry of a refused [job start](jobs-api.md), and never the
repository. Repeated refusals can share one entry.

## Errors

The error body has `message`, `code` (the status) and `errorCode`, the stable
code of the refusal. A code that has arguments also has `errorArgs`. A refusal of a save that closes a loop of units
also has `units`: the units of the loop that you can read, in order, each with
`id`, `tool` and `name`. A unit on which you do not hold `unit:read` is not in
`units`, and `message` gives only the number of such units. The first and the
last unit of a loop are the same unit.

| Status | `errorCode` | Cause |
| --- | --- | --- |
| 400 | `request.body-invalid` | The body is not one JSON object with known fields, or is larger than 32 KiB |
| 400 | `trigger.invalid` | A value fails validation: the kind, the frequency, the source, the paths, the reason or the location |
| 400 | `request.idempotency-key-unsupported` | A route other than the fire route got an `Idempotency-Key` header |
| 400 | `request.idempotency-key-invalid` | The `Idempotency-Key` header of a fire is not one valid key, or it starts with `drift-` |
| 403 | `trigger.saver-denied` | The person who saves or fires has no principal record that holds the actions of a start, or the last saver lost access. Also when a service classification rule made the author or the last saver a service principal. A new principal that has the subject of the last saver does not count as the last saver |
| 401 | `auth.unauthenticated` | The request has no valid credential |
| 401 | `session.ended-by-time` | The console session of the caller ended by its idle limit or its maximum length |
| 429 | `auth.rate-limited` | Too many sign-ins from the address of the request failed |
| 403 | `access.denied` | The caller lacks an action, or the stack or workspace to change does not exist |
| 403 | `access.ip-not-allowed`, `session.csrf`, `session.other-site`, `gate.limited`, `gate.limit-principal`, `gate.rule-failed` | Another cause of a 403, for example an address outside the IP allowlist of the namespace |
| 404 | `trigger.not-found` | The namespace, the unit or the trigger does not exist, or the caller cannot read it. One code answers all of these |
| 421 | `namespace.not-home` | The namespace has another primary installation |
| 503 | `maintenance.in-maintenance` | The installation is in maintenance mode |
| 409 | `lock.locked` | A manual lock refuses the request. `errorArgs` names the `holder`, the time `since`, the locked object (`lockedKind`: `namespace`, `collection`, `stack` or `workspace`, and `locked`) and the refused unit (`refusedKind`: `stack` or `workspace`, and `refused`). Each name has the form `namespace` or `namespace/name`, up to 401 characters for a unit. It never holds the reason of the lock |
| 500 | `server.internal` | The server failed with an error that it does not classify, or it cannot read whether a rule classified the author or the last saver. It saves and starts nothing |
| 409 | `trigger.cycle` | The `follows` trigger closes a loop of units |
| 409 | `trigger.disabled` | A fire of a trigger that is off |
| 409 | `trigger.fire-conflict` | A second fire with the same key, or without a key in the same minute, with another reason or location |
| 409 | `namespace.fenced` | The namespace moved to another installation during the call. Try again. |
| 409 | `runner.pool-required` | The namespace needs a runner pool with the purpose `jobs` to save a trigger that is on, and to fire any trigger. A save with `"enabled": false` needs no pool. For a schedule save, `errorArgs` gives `purpose=jobs` and `feature=schedule-triggers`. Other saves and manual fires give `purpose=jobs` and `feature=run-triggers`. The server saves no change. See the [command to make a pool](../guides/runner-pools.md#make-a-pool). |
| 409, 422, 429 | `job.frozen`, `job.unsupported`, `job.limit` | The refusal of the job service |
| 503 | `job.check-unavailable` | The server cannot read the unit at a fire. The server made no job, and its log has the cause. Another failed read can give another code. Send the request again |
| 403 | `job.policy-denied`, `job.gate-enforced`, `job.agent-denied` | The refusal of the job service |
| 422 | `job.ref-not-found` | The connection of the location does not find the ref, the commit or the repository. The server makes no job. |
| 503 | `job.source-unavailable` | The Git host did not give the commit of the location. The server makes no job. Start it again after the time in the header `Retry-After`. |
| 503 | `job.source-filter-unavailable` | The server cannot read the source filter of the namespace. The server makes no job. Start it again later. |
| 429 | `job.source-limit` | Too many starts of the caller or of the namespace asked the Git host and [made no job](jobs-api.md#limit-of-the-starts-that-make-no-job). Start it again after the time in the header `Retry-After`. |
| 400, 403, 404, 409, 422, 503 | `job.secrets-withheld` and the `profile.*` codes | An attached profile refuses the start, as in [Start a job](jobs-api.md) |

An error text never holds the text of an internal failure.
