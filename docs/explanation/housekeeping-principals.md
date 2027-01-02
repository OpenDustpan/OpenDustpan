# Housekeeping principals

The server does some work with no person in the loop: it sweeps old data,
ends expired access and rotates keys. Each of these tasks runs as its own
principal, a housekeeping principal. A housekeeping principal has the kind
`service` and the source `builtin`. It holds stored grants, like any other
principal. You can list, read and revoke them.

This page tells you which housekeeping principals exist, what each one does
and when it runs, and what happens when you revoke a grant.

## Why each task has its own principal

- **You can see who acted.** Each audit entry of a task has the principal of
  the task as its subject. For example, the sweep of inactive tokens writes
  `housekeeping:token-sweep`, not `@server`.
- **You can see what each task may do.** The permission of a task is a stored
  grant with a role, an object, a creator and a time. No rule in code gives a
  housekeeping principal an action.
- **You can stop one task.** When you revoke the grant of one task, only that
  task stops. The other tasks continue to run.

## The housekeeping principals

The server makes 18 housekeeping principals at install time. The ID of each one
is `prn-housekeeping-<name>` and its subject is `housekeeping:<name>`. A role on
the installation is a grant on `@server` that the install writes. A role on
each namespace is a grant that the server writes when it creates the namespace.

| Principal | What it does | Role on the installation | Role on each namespace | When it runs |
| --- | --- | --- | --- | --- |
| `housekeeping:agent-reaper` | Ends the stale runs and reveals of agents. | `housekeeping-agent-reveal-sweep` | `housekeeping-agent-run-reaper` | Not scheduled in this version. |
| `housekeeping:artifact-sweep` | Deletes the blobs of job artifacts that ended. | `housekeeping-artifact-sweep` | none | Each hour. |
| `housekeeping:blob-sweep` | Deletes expired and unreferenced state blobs of workspaces. | `housekeeping-blob-sweep` | none | When a state version is declared, and when a workspace is deleted. |
| `housekeeping:changeorder-expiry` | Ends idle change orders whose 30-day timeout passed. | none | `housekeeping-changeorder-expiry` | Each hour. |
| `housekeeping:checkpoint-sweep` | Deletes the checkpoints of stacks that a later checkpoint replaced. | `housekeeping-checkpoint-sweep` | none | Each 15 minutes. |
| `housekeeping:grant-expiry` | Ends the grants whose expiry passed. | `housekeeping-grant-expiry` | none | Each minute. |
| `housekeeping:history-retention` | Redacts stored plans and job logs after their retention period. | none | `housekeeping-history-retention` | Each 10 minutes. |
| `housekeeping:issuer-rotation` | Rotates the signing keys of the issuer of each namespace, and checks the copy of the keys. | none | `housekeeping-issuer-rotation` | Each 24 hours. |
| `housekeeping:item-key-cleanup` | Deletes the item key blobs that no record names. | none | `housekeeping-item-key-cleanup` | Each 6 hours. |
| `housekeeping:job-reconcile` | Ends the jobs that stopped with no result. Reads the review request of a write-back job through the Git host connection of its namespace, and records its merge or its close. | none | `housekeeping-job-reconcile` | Each minute, after the delivery of a review request, after an event that says that a review request ended, and when a server starts. |
| `housekeeping:name-lock-prune` | Deletes old counts of failed sign-ins by name. | `housekeeping-name-lock-prune` | none | Each hour. |
| `housekeeping:profile-purge` | Purges the deleted profiles whose recovery window ended. | none | `housekeeping-profile-purge` | Each hour. |
| `housekeeping:registry-sweep` | Deletes the registry files that no release names. | `housekeeping-registry-sweep` | none | Each hour. |
| `housekeeping:saved-view-cleanup` | Deletes the saved views of a deleted owner. | none | `housekeeping-saved-view-cleanup` | Not scheduled in this version. |
| `housekeeping:source-sweep` | Deletes the code of runner jobs that no job used for 7 days. | `housekeeping-source-sweep` | none | Each hour. |
| `housekeeping:temp-admin-expiry` | Ends the temporary administrators whose period ended. Warns before the last site administrator expires. | `housekeeping-temp-admin-expiry` | none | Each hour, and at the first use of an ended record. The warning: each 5 minutes. |
| `housekeeping:token-sweep` | Disables inactive access tokens and accounts under the token policy. | `housekeeping-token-sweep` | none | Each hour. |
| `housekeeping:write-back-cleanup` | Closes the review request and deletes the branch of a write-back job that ended without success. | none | `housekeeping-write-back-cleanup` | After the end of such a job. |

## Find the principals and their grants

- List the principals: `GET /api/server/principals?kind=service&source=builtin`.
- Read what one principal may do:
  `GET /api/dustpan/v1/access-review?subject=principal:<id>`, and for a role on a
  namespace, `GET /api/dustpan/v1/namespaces/{namespace}/access-review?subject=principal:<id>`.
- List the grants of one role on the installation, for example
  `GET /api/server/grants?role=housekeeping-token-sweep`.
- Read the audit entries of the tasks: `GET /api/audit/entries?organization=@server`
  for the tasks on the installation, and
  `GET /api/audit/entries?organization=<namespace>` for the tasks in a
  namespace. The subject of each entry is the principal of the task.

The guide [Principals and groups](../guides/principals-and-groups.md) gives the
commands with `curl`.

## Revoke a grant and grant it again

To stop one task, revoke its grant: `DELETE /api/server/grants/{id}` for a
grant on the installation, or the revoke route of the namespace for a grant on
a namespace. You need `server:manage-access` on the object of the grant.

After the revoke, the next run of the task changes nothing. It writes one audit
entry with the outcome `denied`. The entry names the principal and the action
that it does not hold, for example
`denied: housekeeping:token-sweep may not server:manage-token-policy`. The
other tasks continue to run. A task that stops this way stays stopped until you
grant the role again.

For change order expiry, the first refused check stops the remaining orders of
that namespace for that run and writes one `denied` entry. Other namespaces
continue. If the grant is revoked during a run, orders that already expired
stay expired. Without `housekeeping:changeorder-expiry`, idle orders in the
namespace stay open.

Some tasks protect access. When you stop them, expired access stays in the records:

- Without `housekeeping:token-sweep`, inactive tokens are not disabled by the
  sweep. A token that the policy counts as inactive is still refused when it is
  used.
- Without `housekeeping:temp-admin-expiry`, the records of ended temporary
  administrators stay. A temporary administrator whose period ended still
  cannot sign in. The server also gives no warning before the last site
  administrator expires.
- Without `housekeeping:grant-expiry`, expired grants stay in the list. The
  server does not honor an expired grant.

To start a task again, grant its role to its principal again, on the same
object: `POST /api/server/grants` with the body
`{"subject":"principal:prn-housekeeping-token-sweep","role":"housekeeping-token-sweep"}`
for a role on the installation.

## Access limits

A housekeeping principal acts with the credential `server`. An access limit stops
a task only when its text names that credential. The guide [Limits and the work of
the server](../guides/state-write-gates.md#limits-and-the-work-of-the-server) has
an example.

## What the server refuses

A housekeeping principal acts only in the process of the server:

- The server refuses an access token, a session, a trust rule and a token
  exchange for a housekeeping principal. A request for a token of one answers
  `403` with the code `principal.housekeeping`.
- A grant to a housekeeping principal of a role that its purpose does not hold
  answers `422` with the code `access.grant-out-of-purpose` and the name of the
  purpose. The roles of each purpose are in the table above.
- The server refuses to create a principal with a subject that starts with
  `housekeeping:`, to delete a housekeeping principal, and to add one to a
  group.
- A restore refuses a backup with a changed or missing housekeeping principal,
  with the error `backup data is corrupt`.
