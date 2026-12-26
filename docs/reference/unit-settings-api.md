# Unit settings API

The settings of a unit tell the server where the code of the unit is, which
executor runs its jobs, and which runner pool and custom steps it uses. A unit
is a stack or a workspace. The server reads the settings of the unit at the
start of a job and fixes them in the job. A later change of the settings does
not change a job that exists.

Each unit has at most one settings record. A namespace has defaults for the
runner pool only. The default Git host connection belongs to the
[Git host connections](git-host-api.md) of the namespace. There is no merge by
field across levels: a field comes from the record of the unit, or from the next
level, or from a built-in value. Each answer shows the effective value of each
field and its origin.

## Paths

The paths of the API start with `/api/dustpan/v1`. Each path in this page is
relative to that prefix. The caller signs in as for the other APIs, with an
access token or a console session. `{unit_id}` is the stable ID of the stack or
workspace.

| Method and path | Actions | Answer |
| --- | --- | --- |
| `GET /namespaces/{namespace}/units/{unit_id}/settings` | `namespace:read`, `unit:read` | The settings, the effective values and the version |
| `PUT /namespaces/{namespace}/units/{unit_id}/settings` | `namespace:read`, `unit:read`, `unit:manage`, and the extra actions below | The stored settings |
| `DELETE /namespaces/{namespace}/units/{unit_id}/settings` | `namespace:read`, `unit:read`, `unit:manage` | Status 204 |
| `GET /namespaces/{namespace}/units/{unit_id}/settings/execution` | `namespace:read`, `unit:read` | The execution settings that a start would use now |
| `GET /namespaces/{namespace}/units/{unit_id}/settings/suggestions` | `namespace:read`, `unit:read` | The suggestions for the code location |
| `GET /namespaces/{namespace}/settings/unit-defaults` | `namespace:read` | The unit defaults of the namespace |
| `PUT /namespaces/{namespace}/settings/unit-defaults` | `namespace:read`, `namespace:admin` | The stored unit defaults |
| `POST /namespaces/{namespace}/unit-settings/bulk-put` | `namespace:read`, and the actions of a `PUT` for each unit | One result for each unit |

The server checks the actions in this order. A caller who lacks `namespace:read`
or `unit:read` gets 404, the same answer as for an object that does not exist.
This holds for a namespace or a unit that does not exist, a unit of another
namespace than the path, a deleted unit, and an ID that is not valid. A caller
who lacks another action gets 403, and the server writes an audit entry of the
refusal.

A `PUT` needs more actions when its body asks for them:

| Action | When |
| --- | --- |
| `namespace:use-git-host-connection` on the namespace | The body names a connection that the record did not name, or the effective connection changes. |
| `unit:define-steps` on the unit | The body changes the custom steps, or the source or the profile of the execution settings. |
| `profile:read` on the profile | The body selects a profile that the record did not select. |

A `DELETE` of settings that have custom steps or select a profile needs
`unit:define-steps` too, because the unit then runs other commands.

The built-in role `maintainer` holds `namespace:use-git-host-connection`.
The role `admin` holds every action of the data family. It holds `namespace:use-git-host-connection` and `unit:define-steps`.

The server checks `namespace:use-git-host-connection` on the namespace for now,
not on one connection. A connection has no object of its own in the grants yet.
A grant for one connection alone does not give the action: the holder needs the
action on the namespace.

## Idempotency-Key

`PUT` and `DELETE` of the settings, `PUT` of the unit defaults and the bulk call
take the optional header `Idempotency-Key`. A client that retries a call after a
time-out sends the same key and the same request. The key has 1 to 255 printable
ASCII characters. The server keeps the record of a key for 24 hours.

- The first request runs. The server stores its answer in the same transaction
  as the write, so a crash never leaves an answer without its write.
- A second request with the same key and the same request does not write again.
  It answers the first answer with the header `Idempotent-Replayed: true`.
- Before it answers, a replay checks the actions again. A caller who lost an
  action gets 403 and not the stored answer. With a key, a `PUT` of the settings
  needs `namespace:use-git-host-connection` for each connection that the body
  names, and `unit:define-steps` when the body sets steps or an execution source.
  It needs `profile:read` on the profile that the body names. A replay cannot
  compare the body with the record that the first request changed.
- A replay of a `DELETE` checks `unit:manage` only. The first request deleted the
  record, so the server cannot tell if it had steps or an execution source. The
  stored answer has no content.
- This rule has a cost. A caller who holds `unit:manage` but not
  `namespace:use-git-host-connection` cannot send a `PUT` with a key that names
  a connection, also when the record already names that connection. The same
  caller can send the `PUT` without a key, because that path needs the action
  only when the connection changes. A workflow engine that retries calls sends
  a key, so its identity needs the action.
- The server compares a request with the first request by the body, the query
  and the `If-Match` header. The same key and the same body with another
  `If-Match` version is another request: it fails with 422 and the code
  `request.idempotency-key-reused`.
- The same key with another request fails with 422 and the code
  `request.idempotency-key-reused`.
- A request with a key whose first request has not ended fails with 409 and the
  code `request.idempotency-key-in-progress`.
- A key that is not valid fails with 400 and the code
  `request.idempotency-key-invalid`.
- A write that fails stores no answer, so a retry with the same key runs the
  write again.
- A server that keeps no replay records fails a request with a key with 400 and
  the code `request.idempotency-key-unsupported`, because it does not ignore the
  key. The `GET` routes ignore the header.

The bulk call keeps one record for each unit. A retry with the same key answers
the stored result of each unit that the first call wrote, and does each unit that
failed again. The same key with another body fails with 422. A retry that finds
the call done has the header `Idempotent-Replayed: true`.

## The settings document

An answer to a read or a write holds these fields.

| Field | Content |
| --- | --- |
| `unitID` | The stable ID of the unit |
| `namespace` | The name of the namespace |
| `version` | The number of writes of the record. It is 0 for a unit with no record. |
| `updatedAt` | The time of the last write, or an empty text for a unit with no record |
| `settings` | The fields of the record, as the table below shows. An empty field is a field that the record does not set. |
| `effective` | The effective value of each field, as `{"value": ..., "origin": ...}` |

The answer has the header `ETag` with the version in quotes, for example `"3"`.

### The fields of the record

| Field | Content | Effective value when the record sets none |
| --- | --- | --- |
| `executor` | `runner` or `write-back` | `runner` when the namespace has a runner pool for jobs, else `write-back` |
| `pool` | The ID of the runner pool for jobs | The default pool of the namespace, else none |
| `codeLocation.connection` | The ID of the Git host connection | The default connection of the namespace, else none |
| `codeLocation.repository` | The repository, as `owner/name`, or an `https` URL with no user name | None |
| `codeLocation.ref` | The branch that the unit deploys from | None |
| `codeLocation.directory` | The working directory: a clean relative path in the repository. `.` is the root: a write stores it as an empty directory. The record then shows `""`, and the effective value is `.` from the built-in default. | `.` |
| `writeBack.delivery` | `review-request` or `direct-push` | `review-request` |
| `writeBack.files` | The config files of the unit that a write-back can edit, at most 16 | The default file of the tool: `Pulumi.<stack>.yaml` for a stack, `<workspace>.auto.tfvars.json` for a workspace |
| `reviewRequests.enabled` | `true` to turn pull request automation on | `false` |
| `steps` | The custom steps | None: the default steps of the tool |
| `execution.source` | `default` or `profile`: where the commands and the time limits of the jobs come from | `default` |
| `execution.profile` | The ID of the profile, for the source `profile` only | None |

A step has `name`, `role`, `phase`, `args`, `env`, `dir`, `timeoutSeconds`,
`allowFailure` and `outputs`. The server sets whether a step changes
resources, so the body has no field for it.

### The origin of a value

| Origin | Meaning |
| --- | --- |
| `unit` | The record of the unit sets the field. |
| `namespace-default` | The defaults of the namespace give the field. |
| `built-in-default` | No level sets the field, and the server gives its built-in value. An empty value means that nothing sets the field. |

A job that needs a field with no value fails at its start with a message that
names the field.

A job that names no location uses the effective location: the connection, the
repository, the ref and the directory of the unit settings. A job that names no
pool uses the effective pool. A value in the start request wins over the
settings. The job lists the values that it took from the settings in its
`defaulted` field. A connection of another namespace gets the same refusal as a
connection that does not exist.

## Read

`GET .../settings` answers 200 for a unit with no record too. It then has
`version` 0, and every field comes from the namespace or from the built-in
value.

## Store

`PUT .../settings` replaces the whole record. The body is one JSON object of at
most 256 KiB with the fields `executor`, `pool`, `codeLocation`, `writeBack`,
`reviewRequests`, `steps` and `execution`. A field that is not in the list fails
the request with 400. A body of `null`, a body that is not one object, and an object that
names a key two times also fail with 400 and the code `request.body-invalid`.
The same rule applies to the body of the unit defaults and of the bulk call.
A body cannot set the unit, the version or the time.

The request must have the header `If-Match` with the version that the caller
read, in quotes. Use `"0"` for a unit with no record.

| Request | Answer |
| --- | --- |
| No `If-Match` header | 428, code `request.precondition-required` |
| A value that is not one version in quotes | 400, code `request.if-match-invalid` |
| A version that is not the stored version | 412, code `request.precondition-failed`. Read the settings again. |

A write that changes no field writes nothing: the version, the time and the
audit log stay as they are.

The server refuses a value and never changes it. A refusal has status 400 and the
code `unit-settings.invalid` for each of these:

- a `directory` or a file that is absolute, holds `..`, a control character or a
  backslash, or holds a part of CI configuration such as `.github`,
- a `ref`, a `repository` or a `connection` that starts with `-` or holds a
  control character or a space,
- a `repository` URL with a user name, a password, a query or a fragment,
- a `repository` URL whose host is not a DNS name: an IP address such as
  `10.0.0.5` or `[fd00::1]`, a number such as `2130706433`, or `localhost`,
- a value of `executor` or `delivery` that is not in the list,
- more than 16 files, or a file in the list twice,
- an `execution` with no `source`, with a `source` that is not in the list, or
  with a `profile` that does not agree with the source,
- a body with no `execution` for a unit that has a source. Send the source
  again, or send `{"source": "default"}` to go back to the default steps,
- a step that does not pass the rules of a custom step, for example a variable
  name that carries a credential.

A write also fails with 422 in these cases:

| Code | Meaning |
| --- | --- |
| `unit-settings.connection-unknown` | The namespace has no connection with this ID. |
| `unit-settings.connection-lacks-capability` | The connection cannot do what the settings use it for. Write-back needs `files`, `compare` and `commit`, and a review request adds `review`. Pull request automation needs `events`. A connection with no push access has neither `commit` nor `review`. |
| `unit-settings.pool-unknown` | The namespace has no runner pool for jobs with this ID. |
| `unit-settings.profile-unknown` | The namespace has no profile with this ID. |

The check of the capabilities reads the push flag of the connection. It makes no
call to the Git host.

Each write appends one audit entry in the transaction of the write. The entry has
the action `unit-settings-changed`, and one change for each field, with the old
and the new value. The entry holds the number of the steps and a digest of them,
and never an argument of a step.

## Reset

`DELETE .../settings` deletes the record at the version of `If-Match`. Every
field then comes from the namespace or from the built-in value. It answers 404
for a unit with no record. The audit entry has the action `unit-settings-reset`.

## Execution settings

The execution settings give the commands and the time limits of the jobs of a
unit on a runner. The source `default` gives the default steps of the tool. The
source `profile` gives the [execution block](profiles-api.md) of one profile. A
unit selects its source. The server never searches for another one.

Each start reads the newest revision of the profile, and the job keeps that
revision. A later revision does not change a job that started. When someone
retracts the revision or deletes the profile before a runner takes the job, the
job fails and its reason says so. Start a new job then. A drift check always has
the default steps.

`GET .../settings/execution` answers what a start would use now:

| Field | Content |
| --- | --- |
| `source` | `default` or `profile` |
| `profile` | The ID of the profile, or an empty text |
| `revision` | The revision that a start would use, or 0 |
| `revisionOrigin` | `newest-revision` for a profile, or an empty text |
| `digest` | The SHA-256 digest of the block, or an empty text |
| `refusal` | The `reason` and the `message` of the refusal that a start would get, or `null` |
| `block` | The `image`, the `commands` of each operation and `timeoutsSeconds` of each phase, or `null` |
| `blockWithheld` | `true` when the caller does not have `profile:read` on the profile. `block` is then `null`. |

A source that a start cannot use stops the start with status 409. The server
never uses the default steps in its place, and it writes an audit entry with the
outcome denied:

| Code | Meaning | What to do |
| --- | --- | --- |
| `execution.source-missing` | The profile does not exist, or it has no execution block. | Select another source in the settings of the unit, or add a block to the profile. |
| `execution.stored-steps` | The unit stores custom steps and selects a profile. | Put the steps in the profile. Then save the settings of the unit with no `steps`. |
| `execution.invalid` | The block or its document is not valid. | Save a new revision of the profile. |
| `execution.limit` | The block is larger than 64 KiB. | Save a smaller block. |
| `execution.image-unsupported` | The block names an image, and no runner of this version starts a container. | Save the block with no `image`. |
| `execution.plan-revision` | The revision that the job kept cannot be used any more. | Start a new plan. |

A retry of a start with the same `Idempotency-Key` answers the first job, also
when the profile changed after the start.

## Suggestions

`GET .../settings/suggestions` answers `{"suggestions": [...]}`. A suggestion
is a code location that the git details of a recent update of the unit name:
`repository`, `commit`, `source`, `updateId` and `observedAt`. The route reads
and writes nothing else. It never sets a field: a person accepts a suggestion by
saving the settings. The list is empty until the server records the git details
of updates. The server keeps none yet, so the list is empty for every unit.

## Unit defaults

`GET .../settings/unit-defaults` answers `namespace`, `pool`, `version` and
`updatedAt`, with the header `ETag`. `PUT` replaces the default pool. It has the
same `If-Match` rules as the settings, and its body is `{"pool": "<pool ID>"}`
or `{"pool": ""}` for none. The pool must run jobs in the same namespace. The
change applies to the jobs that start later, and it changes no record of a unit.
The audit entry has the action `unit-defaults-changed`.

## Bulk call

`POST .../unit-settings/bulk-put` stores one settings body as the settings of
many units. Use it to link many units to their code in one call.

```json
{
  "units": [{"id": "ws-1", "version": 0}, {"id": "ws-2", "version": 3}],
  "settings": {"codeLocation": {"repository": "acme/infra", "ref": "main"}}
}
```

`units` has 1 to 100 entries, and each has the stable unit ID and the version
that the caller read. A call with another number of units fails with 400 and the
code `unit-settings.bulk-size`.

The call is not atomic. For each unit, the server checks the actions, stores the
settings and writes the audit entry, as a `PUT` on that unit does. A unit that
fails does not stop or undo the others. The answer is 200 with one result for each
unit, in the order of the request:

```json
{"results": [
  {"id": "ws-1", "status": "ok", "version": 1},
  {"id": "ws-2", "status": "error", "version": 0,
   "error": {"code": 412, "errorCode": "request.precondition-failed", "message": "..."}}
]}
```

The `error` of a result is the error that a call on that unit alone answers. A
unit that does not exist and a unit that the caller cannot read give the same
error.

## Errors

The answers have the shape of the other tool-neutral APIs. See
[Error codes of the tool-neutral APIs](tool-neutral-error-codes.md). The codes
of this API:

| Code | Status | Meaning |
| --- | --- | --- |
| `unit-settings.not-found` | 404 | The namespace or the unit does not exist, the caller cannot read it, or a reset found no record. |
| `unit-settings.invalid` | 400 | A field of the settings is not valid. |
| `unit-settings.bulk-size` | 400 | A bulk call names no unit, or more than 100. |
| `unit-settings.connection-unknown` | 422 | The namespace has no connection with this ID. |
| `unit-settings.connection-lacks-capability` | 422 | The connection cannot do what the settings use it for. |
| `unit-settings.pool-unknown` | 422 | The namespace has no runner pool for jobs with this ID. |
| `unit-settings.profile-unknown` | 422 | The namespace has no profile with this ID. |
