# Job-start idempotency

An agent can start a job again after a failure without a second job. Send the
header `Idempotency-Key` with the start request. A retry with the same key and
the same request returns the answer of the first start. The job keeps its
commit, also when the branch moved between the two requests.

The route is `POST /api/dustpan/v1/namespaces/{namespace}/jobs`. The
[jobs API](jobs-api.md) describes the body of the start and the permissions.

## Idempotency-Key retention

A key names its job for 24 hours after the start.
The record is in the durable store of the installation.

| Time of the retry | Result |
| --- | --- |
| 24 hours or less after the first start | The server returns the stored answer. The status is 201, the answer has the header `Idempotent-Replayed: true`, and the job ID is the same. The server starts no second job. |
| More than 24 hours after the first start | The server treats the key as new. It starts a new job with a new job ID. |

A restart or a failover of the server does not remove the record. A retry
within the 24 hours finds it.

When a new start takes an expired key, the server writes an audit entry with
the action `job:key-expired` that names the old job.

The key belongs to the caller. The same key from another caller starts another
job. The server also compares the stable ID of the principal record that started
the job, not only its subject. If an administrator recreates a principal with
the same subject, a retry within the 24 hours fails with 422 and the code
`request.idempotency-key-reused`. The server does not return the job of the old
principal.

A start with the same key and another request within the 24 hours fails with
422 and the code `request.idempotency-key-reused`. The server compares the
workspace, the operation, the pool, the required labels (`requiredLabels`), the
location and the reason. A retry with other required labels, also with one
more label or one label less, is another request. To read the jobs of the
namespace, send `GET /api/dustpan/v1/namespaces/{namespace}/jobs`. Add
`?unit={unit_id}` to read only the jobs of the workspace. Each job has
`createdAt`. Find the job whose `createdAt` is closest to, and after, the time
of the first request. The answer does not show the key. To start the other request, send a new
`Idempotency-Key`.

The retention is 24 hours. This version has no setting for it.

## A key that names a job on another stack or workspace

A key belongs to the caller and to the namespace. It does not belong to a
stack or a workspace. After 24 hours, a start on one stack or workspace can
take a key that names a job on another stack or workspace of the same
namespace. Within the 24 hours, the same key with a start
on another stack or workspace fails with 422 and the code `request.idempotency-key-reused`.

When the server takes the expired key, it takes the key from the old job. The
server does not check the permissions of the caller on the old stack or
workspace. The reason is that the server stores the key with the name of the
caller. The old job is a job that the same caller started with this key, and
the caller holds the permission for the new start. The change removes the key
and adds 1 to the version of the old job. It changes no other field. The audit
entry records the change.

The audit entry `job:key-expired` names these facts:

| Field | Value |
| --- | --- |
| Object | The stack or workspace of the old job. |
| Job | The old job. |
| Subject | The caller that sent the new start. |
| Reason | The old job, and the IDs of the old stack or workspace and of the new one. |

Another caller that sends the same key string gets another key. The server
does not touch the job of the first caller.

If the clear fails, the start fails and the old job keeps its key. Send the
start again with the same key.

## Related

- [Jobs API](jobs-api.md)
