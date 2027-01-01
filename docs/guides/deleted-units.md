# Deleted units

This guide shows how to delete a unit that still has resources, and how to list,
restore and purge deleted units through the inventory API.

A delete is a soft delete. `pulumi stack rm` and `tofu workspace delete`
take the unit out of every list and free its name at once. OpenDustpan keeps
the state, the history and the secrets of the unit until its retention
period ends.

When the retention period of a unit ends, the retention expiry purges the
unit. An admin can also purge a unit through the API before that time.

The list of deleted units has a path under `/api/dustpan/v1`. The restore and
the final delete have no path under `/api/dustpan/v1` yet: they use the paths
under `/api/inventory/` that this guide shows. See
`docs/reference/inventory-api.md`.

## Delete a stack that still has resources

`pulumi stack rm` without `--force` refuses a stack whose latest state still
holds resources. The Pulumi CLI prints that the stack still has resources. Run
`pulumi destroy` first, or delete with `--force`.

`pulumi stack rm --force` of a stack that still holds resources needs the
action `unit:delete-forced` on the stack, next to `unit:manage`. The `admin`
role holds it. The `maintainer` and `writer` roles do not, so they cannot delete
resources from the record of the server by mistake. A caller without the action
gets 403, the stack stays, and the audit log gets one entry with the outcome
`denied` and the action `unit:delete-forced`:

```text
error: [403] Forbidden: the stack still manages resources. A forced delete needs the action unit:delete-forced. Run pulumi destroy first, or ask an administrator for the action.
```

A forced delete that the server accepts writes its audit entry with the action
`unit:delete-forced`. A forced delete of a stack with no resources needs
`unit:manage` only, and its entry has the action `unit:manage`. The server
counts the resources of the latest state of the stack. When it cannot read
that state, it counts the stack as a stack with resources.

## Delete a workspace that still has resources

`tofu workspace delete` without `-force` stops in OpenTofu when the state still
holds resources. Run `tofu destroy` first, or ask an admin to delete with
`-force`.

`tofu workspace delete -force` of a workspace that still holds resources needs
the action `unit:delete-forced` on the workspace, next to `unit:manage`. The
`admin` role holds it. The `maintainer` and `writer` roles do not. A caller without
the action gets 403, the workspace stays, and the audit log gets an entry with the
outcome `denied` and the action `unit:delete-forced`:

```text
Error: Workspace deletion failed

Failed to delete the given workspace: error deleting workspace web:
forbidden

The workspace was not deleted. Its state still lists resources, or the server
cannot read the state. If the state lists resources, run tofu destroy first.
If not, ask an administrator with the action unit:delete-forced to delete the
workspace.
```

The server counts the resources that the state lists. It does not look at the
cloud. When someone already deleted the resources by hand, run
`tofu apply -refresh-only` first. OpenTofu compares the state with the cloud, shows
the resources that are gone, and writes a state without them after you answer `yes`.
Read the list before you answer. With wrong credentials for a provider, OpenTofu can
show a resource as gone that still exists. Then delete the workspace.

The server counts the resources of the current state for each delete. It keeps no
count. When it cannot read the state, it needs `unit:delete-forced` too. This is
the case for a state that OpenTofu encrypts on the client, also when that state
holds no resources. Through `backend "remote"`, such a delete gets the 403 also
with no `-force`. `tofu destroy` does not help here. Ask an admin to delete the
workspace.

An accepted delete of a workspace with resources, or with a state that the server
cannot read, writes its audit entry with the action `unit:delete-forced`. The
delete of a workspace with no resources needs `unit:manage` only, and its entry has
the action `unit:manage`.

When a run writes a new state during the delete, the server answers 409 with
`The state changed during the delete. Run the command again.` The workspace stays.
Before you use `-force` again, find out who wrote the state.

## Set the retention period

`--soft-delete-retention` (`DUSTPAN_SOFT_DELETE_RETENTION`) sets the
retention period. The default is `720h` (30 days). The minimum is `1h`. A
new period applies to units that you delete after the change. A unit that is
already deleted keeps its purge time.

## List the deleted units

`GET /api/dustpan/v1/namespaces/<namespace>/deleted-units` lists one page of
the deleted units of the namespace, ordered by tool, then name, then unit ID.
It needs the action `namespace:read` on the namespace. The list holds only
the units that you can read: a grant of `unit:read` on the installation or
on the namespace shows every deleted unit of the namespace. A grant on one
unit shows nothing after the unit is deleted, because a grant on a unit
follows a unit that exists. A grant of `unit:read` on a collection shows
each deleted unit of that collection in the namespace, because a deleted unit
keeps its collection until the collection is deleted. A grant on a collection
of another namespace shows nothing. A grant on the collection alone gives 403,
because the list also needs `namespace:read` on the namespace. The server
checks `namespace:read` first, and then the grant of `unit:read`.

These query values filter and page the list:

- `tool`: `pulumi` or `opentofu` (the labels `Pulumi` and `OpenTofu` also
  work). The server does not check the value. A value that is not one of
  these matches no unit, and the answer is `200` with an empty list.
- `namePrefix`: the start of the unit name, case-sensitive. For a Pulumi
  stack the name is `<project>/<stack>`.
- `purgeWithinDays`: only units whose retention period ends in this number
  of days or less, from 0 to 3650. A unit whose retention period has ended
  also matches.
- `pageSize`: the page size, from 1 to 500. The default (missing) is 50.
- `pageToken`: the `nextPageToken` value of the previous page. Send it with the same `tool`, `namePrefix` and `purgeWithinDays` values. A `pageToken` from a list with other filters answers 400. The `pageSize` can change from page to page.

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_ADMIN_TOKEN" | curl -H @- \
  "https://dustpan.example/api/dustpan/v1/namespaces/acme/deleted-units?tool=pulumi&pageSize=20"
```

The answer has `units`, `total` and `nextPageToken`. Each unit has `tool`,
`reference`, `namespace`, `name`, `unitID`, `deletedAt` and `purgeAfter`
(RFC 3339 times in UTC). `total` counts the deleted units that match the
filters and that you can read. `nextPageToken` is not in the answer on the last page.

## Restore a deleted unit

`POST /api/inventory/deleted-units/<tool>/<unitID>/restore?organization=<namespace>`
restores the unit with its state, its history and its secrets. It needs the
action `unit:restore`. The maintainer and admin roles have it.

Send `{}` to restore the unit under its name before the delete. If a live
unit holds that name, the server answers 409. Then send a new name:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_ADMIN_TOKEN" | curl -X POST -H @- \
  -d '{"name": "prod-restored"}' \
  "https://dustpan.example/api/inventory/deleted-units/pulumi/<unitID>/restore?organization=acme"
```

For a Pulumi stack the new name is the stack name. The stack stays in its
project. The server checks the new name with the name rules of the tool and
answers 400 for a name that is not valid. The answer is the live unit with
the same `unitID`.

The gates and the access limits of the unit stay with it through the delete
and the restore, also under a new name. A live unit that has the name of the
deleted unit has its own gates and access limits.

## Purge a deleted unit

`DELETE /api/inventory/deleted-units/<tool>/<unitID>?organization=<namespace>`
deletes the unit for good before its retention period ends. It needs the
action `unit:purge`. Only the admin role has it. The server answers 204.
A purge cannot be undone.

The server keeps a record of each purge. When you restore a backup from before
the purge, the restore purges the unit again. See
[Purged and redacted content after a restore](backup-restore-upgrade.md#purged-and-redacted-content-after-a-restore).

A purge does not change the backups. The content of the unit stays in each
backup from before the purge until you delete that backup. A person who can
read the backup target can read what the backup does not encrypt.

## Errors

- 404: the namespace has no deleted unit with this tool and ID. A live unit
  or a purged unit also answers 404.
- 409: a live unit holds the name, or a failover fenced the write.
- 403: a gate or an access limit of the deleted unit, of its collection or of
  its namespace refuses the restore or the purge. The message holds the message
  of the gate, the error code and the ID of the decision record. The server
  checks the gates of the deleted unit, not the gates of a live unit that has
  its name now. See [Gates and access limits on state writes](state-write-gates.md).
- 409: a gate gave an error. The message holds the error code and the ID of the
  decision record.
- 503: the policy engine did not answer.
- 421: this installation is not the primary installation of the namespace.

A restore and a purge of the same unit can run at the same time. Each runs
in its own fenced transaction. The second one answers 404 or 409 and changes
nothing.

Each restore and each purge writes one audit entry with the kind `change`.
See [Audit log](audit-log.md).

## The retention expiry

The server runs the retention expiry one time each hour. The first run starts
one hour after the server starts. The run does two things:

1. It purges each deleted unit whose retention period ended, in every
   namespace whose primary installation is this installation. Each purge runs in its own
   fenced transaction and writes one audit entry with the subject `@server`
   and the action `unit:purge`.
2. It finishes the blob purge records. A purge deletes the blobs of the unit
   after its rows, and keeps a blob purge record. A checkpoint save or a
   state upload that started before the purge can still write a blob after
   that delete. So the run deletes the blobs of a record again when the
   record is older than 24 hours, and finishes the record only when no blob
   remains.

An expiry run purges a unit only when its retention period ended at the start of
the run. The purge checks this again in its transaction. So a unit that you
restore and delete again during an expiry run gets its new retention period. A
restore and an expiry purge of the same unit can run at the same time. One of
them wins, and the run counts the other unit as skipped. A failed purge
does not stop the run. The server logs a warning with the unit reference
and the error kind, and the next run tries again.

When an expiry run purges units, the server logs one line with the count and the
oldest purge time among them.

`POST /api/dustpan/v1/deleted-units/sweep` runs the retention expiry now. It needs the action
`server:maintenance` on the installation. Each purge writes its audit entry
with you as the subject. While another expiry run continues on the server, the route
answers 409 at once. Try again later. The answer names each purged unit and
counts the other outcomes:

```json
{
  "purged": [{"tool": "pulumi", "namespace": "acme", "unitID": "stk-1", "reference": "pulumi:acme/web/prod"}],
  "failed": 0,
  "skipped": 0,
  "finishedBlobPurges": 1,
  "pendingBlobPurges": 2,
  "waitingBlobPurges": 1,
  "waitingFor": "backup bkp-1"
}
```

`waitingBlobPurges` counts the pending records whose blobs the run did not
delete because a backup or a restore runs. `waitingFor` names that backup or
restore. It is an empty string when no record waits. A waiting record is not a
failure. See "Blob deletes wait for a backup or a restore" below.

The metric `dustpan_deleted_unit_sweep_total` counts the outcomes of each
expiry run. See [Observe](observe.md).

## Blob deletes wait for a backup or a restore

A backup reads the data of the installation at one point in time, and then
copies each blob that this data names. A restore copies blobs into the live
store before it swaps the data. The server deletes no blob that such a
backup or restore can need while the backup or the restore runs. This applies
to the blobs of a purged stack or workspace, to checkpoints that a new
checkpoint replaces, to the journal of an update that the server builds into a
checkpoint, and to the blobs that no row names.

- A purge commits at once. When a backup or a restore runs, the purge keeps
  the blobs and the blob purge record. The server logs one INFO line with the
  tool, the unit ID and the backup or restore ID.
- A purge of an OpenTofu workspace can still make a running backup fail. The
  purge deletes the data key of the state, and the backup must open each state
  to check it. The backup then ends as `failed` with the cause `data-removed`
  and names the workspace by its ID. Run `opendustpan backup` again: the new
  backup does not hold the purged workspace. A restore that takes its backup of
  the live data at that moment stops, and the live data does not change. Run
  the restore again. The backup does not try again by itself.
- The expiry run deletes the blobs of such a record when it is older than 24
  hours and no backup or restore runs. It counts the record in
  `waitingBlobPurges`.
- A checkpoint that a new save replaces, and the journal blobs of a built
  checkpoint, stay as unused blobs of the update. A later save or the start of
  a later update of the stack deletes them when no backup or restore runs.
- If the server cannot read whether a backup or a restore runs, it deletes
  nothing. It logs a warning with the error kind, and a later run tries again.

A long backup holds the deletes back for its whole run. A backup that
stops without an end keeps them back until the server marks it failed. See
[Back up, restore and upgrade](backup-restore-upgrade.md).

## After an upgrade or an installation restore

At the start, the server logs one line with the count of deleted units whose
retention period has already ended. The first run, one hour later, purges
them. After an upgrade, these are units that you deleted before the server
had an expiry run. After an installation restore, these are units whose retention
period ended after the backup.

To keep such a unit, restore it before the first run. First list the
deleted units whose retention period ends within one day. The units that the
first run purges are in this list. The list holds the units of one
namespace, so list each namespace. The list comes in pages: when the answer has a
`nextPageToken`, send it as `pageToken` to get the next page.

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_ADMIN_TOKEN" | curl -H @- \
  "https://dustpan.example/api/dustpan/v1/namespaces/acme/deleted-units?purgeWithinDays=1"
```

Then restore each unit that you keep, with the `tool` and the `unitID` of the
list:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_ADMIN_TOKEN" | curl -X POST -H @- -d '{}' \
  "https://dustpan.example/api/inventory/deleted-units/<tool>/<unitID>/restore?organization=acme"
```

If a live unit holds its name, the server answers 409. Then send a new name,
as [Restore a deleted unit](#restore-a-deleted-unit) shows.

The retention setting
does not help here: a delete records the end of the retention period of the
unit, and a new setting applies only to later deletes. The retention setting
has no value that turns the purge off.
