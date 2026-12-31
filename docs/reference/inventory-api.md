# Inventory API

The inventory API lists the units of a namespace for all tools in one
document. It also serves the context of a namespace, of a collection and of a unit. A client
that reads the units of a namespace, for example a developer portal, uses
only this API.

## Paths

The paths of the API start with `/api/dustpan/v1`. Each path in this
page is relative to that prefix.

| Method and path | Action | Answer |
| --- | --- | --- |
| `GET /namespaces/{namespace}/units` | `namespace:read`, then `unit:read` on each unit | One page of the units that the caller can read |
| `GET /namespaces/{namespace}/units/{unit_id}/change-hold` | `namespace:read`, `unit:read`, `job:read` and `unit:write-forced` | The [open holds](#release-a-change-hold) of a live unit or a deleted unit selected by `deletedAt` |
| `POST /namespaces/{namespace}/units/{unit_id}/change-hold/release` | `namespace:read`, `unit:read` and `unit:write-forced` | `204` after the release |
| `GET /namespaces/{namespace}/units/{unit_id}/dependents` | `unit:read` on the source | Direct declared followers |
| `GET /namespaces/-/units/{unit_id}` | `unit:read` on the unit, and `namespace:read` on its namespace | One unit |
| `GET /namespaces/{namespace}/deleted-units` | `namespace:read`, then `unit:read` on each unit | One page of the deleted units |
| `GET /namespaces/{namespace}/collections` | `collection:read` | The collections of the namespace |
| `POST /namespaces/{namespace}/collections` | `collection:create` | A new collection |
| `GET /namespaces/{namespace}/collections/{collection}` | `collection:read` | One collection |
| `DELETE /namespaces/{namespace}/collections/{collection}` | `collection:delete` | No body |
| `PUT /namespaces/{namespace}/collections/{collection}/lock` | `unit:lock` | The manual lock of the collection |
| `GET /namespaces/{namespace}/collections/{collection}/lock` | `collection:read` | The manual lock of the collection |
| `DELETE /namespaces/{namespace}/collections/{collection}/lock` | `unit:lock`, and the caller holds the lock | No body |
| `POST /namespaces/{namespace}/collections/{collection}/lock/force-unlock` | `unit:manage` | No body |
| `PUT /namespaces/{namespace}/lock` | `unit:lock` | The manual lock of the namespace |
| `GET /namespaces/{namespace}/lock` | `namespace:read` | The manual lock of the namespace |
| `DELETE /namespaces/{namespace}/lock` | `unit:lock`, and the caller holds the lock | No body |
| `POST /namespaces/{namespace}/lock/force-unlock` | `unit:manage` | No body |
| `POST /namespaces/{namespace}/unit-locks/bulk-lock` | `namespace:read` for the route, then `unit:read` and `unit:lock` on each stack or workspace | One result for each stack or workspace: the manual lock or the error of that stack or workspace. The `Idempotency-Key` header is optional. A retry with the same key and body answers the stored result of each stack or workspace. A result with 5xx or 429 runs again. A retry checks `unit:read` and `unit:lock` again before it answers a stored result. A caller that lost `unit:lock` gets a 403 result and a new denied audit entry. A stored refusal that the retry answers writes no new denied audit entry. The answer has `Idempotent-Replayed: true` only when at least one result came from the store and no result ran again. See [Lock many stacks and workspaces](../guides/manual-locks.md#lock-many-stacks-and-workspaces) |
| `POST /namespaces/{namespace}/unit-locks/bulk-unlock` | `namespace:read` for the route, then `unit:read` and `unit:lock` on each stack or workspace, and the caller holds the lock | One result for each stack or workspace. The `Idempotency-Key` rules are the rules of `bulk-lock` |
| `GET /namespaces/{namespace}/output-sharing` | `namespace:read` | The output sharing setting of the namespace |
| `PUT /namespaces/{namespace}/output-sharing` | `unit:manage-sharing` | The new output sharing setting |
| `GET /namespaces/{namespace}/units/{unit_id}/outputs` | `unit:read-outputs` | The root outputs of the latest state of the unit |
| `POST /namespaces/{namespace}/views` | `view:create`, and the caller is a person | A new saved view |
| `GET /namespaces/{namespace}/views` | `view:read`, and the caller is a person | The saved views of the caller |
| `GET /namespaces/{namespace}/views/{view_id}` | `view:read`, and the caller is a person | One saved view of the caller |
| `DELETE /namespaces/{namespace}/views/{view_id}` | `view:delete`, and the caller is a person | No body |
| `GET /namespaces/{namespace}/views/{view_id}/units` | `view:read` and `namespace:read`, then `unit:read` on each unit | One page of the units of the view |
| `GET /namespaces/{namespace}/context` | `namespace:read` | The context of the namespace |
| `PATCH /namespaces/{namespace}/context` | `namespace:set-context` | The new context |
| `DELETE /namespaces/{namespace}/context` | `namespace:set-context` | No body |
| `GET /namespaces/{namespace}/units/{unit_id}/context` | `unit:read` | The context document of the unit |
| `PATCH /namespaces/{namespace}/units/{unit_id}/context` | `unit:set-context` | The new context |
| `DELETE /namespaces/{namespace}/units/{unit_id}/context` | `unit:set-context` | No body |
| `GET /namespaces/{namespace}/collections/{collection}/context` | `collection:read` | The context document of the collection: the `context` section |
| `PATCH /namespaces/{namespace}/collections/{collection}/context` | `collection:set-context` | The new context |
| `DELETE /namespaces/{namespace}/collections/{collection}/context` | `collection:set-context` | No body |

A unit path holds the unit ID. The unit ID never changes, also when a person
renames the stack or the workspace. The tool is a field of the unit and is not
part of the path.

A caller who cannot read a namespace gets 403 on the unit list. The unit list
holds only the units that the caller can read with `unit:read`. A caller with
`namespace:read` and `unit:read` only gets 403 on each route that changes data.

The collection create and read answers hold `id`, `namespace`, `name` and
`createdAt` in Unix seconds. The collection list holds the same fields for each
entry. The stable `id` has the prefix `col-`. Use it as `collectionID` in
[placement rules](placement-rules-api.md). The name is a label only.

These routes have no path under `/api/dustpan/v1` yet. Use these paths:

- `POST /api/inventory/deleted-units/{tool}/{unitID}/restore?organization={namespace}`
- `DELETE /api/inventory/deleted-units/{tool}/{unitID}?organization={namespace}`
- `PUT /api/inventory/unit-collection?unit={unit reference}`
- `PUT /api/inventory/unit-lock?unit={unit reference}`, `unit:lock`: take a manual lock. The body is `{"reason": "..."}`.
- `GET /api/inventory/unit-lock?unit={unit reference}`, `unit:read`: read the manual lock of the unit.
- `DELETE /api/inventory/unit-lock?unit={unit reference}`, `unit:lock`: the holder ends the lock.
- `POST /api/inventory/unit-lock/force-unlock?unit={unit reference}`, `unit:manage`: end the lock of another person.

The [manual locks guide](../guides/manual-locks.md) describes the lock routes.
The [output sharing guide](../guides/output-sharing.md) describes the routes of
the output sharing setting and the route that reads the outputs of a unit.

The [saved views guide](../guides/saved-views.md) describes the view routes.

## The unit list

`GET /api/dustpan/v1/namespaces/{namespace}/units` answers
`{"units": [...]}`. Each entry has these fields:

| Field | Content |
| --- | --- |
| `tool` | The label of the tool: `Pulumi` or `OpenTofu` |
| `reference` | The unit reference, for example `pulumi:acme/web/prod` |
| `unitID` | The ID of the unit. A rename keeps it. |
| `namespace` | The namespace of the unit |
| `name` | The own name of the unit in its tool |
| `lastChange` | The time of the last change, an RFC 3339 time in UTC |
| `status` | The status. The field is not there when the status is not known. |
| `states` | The states of the unit, as a list of `state` and `since` (an RFC 3339 time in UTC). The list is empty when no state applies. See [Unit states](#unit-states). |
| `resourceCount` | The count of resources. The field is not there when the count is not known. |
| `lock` | `holder`, `since` (an RFC 3339 time in UTC) and `operation`. The field is not there when the unit is not locked. |
| `lastRelease` | The last released lock of an OpenTofu workspace: `id` (the lock ID), `holder`, `releasedBy`, `releasedAt` (an RFC 3339 time in UTC) and `kind` (`normal` or `forced`). A repeated unlock of the same lock succeeds for 24 hours after `releasedAt`, because of this record. The field is not there when the workspace never released a lock, and it is never there for a Pulumi stack. The TFE workspace document does not show it. |
| `changeHolds` | Each open change hold gives its recorded `openedAt` time in UTC and its `reason` code. The list omits job IDs. This field is absent when no opening is recorded or when you request a view at a past time. |
| `manualLock` | The manual lock that covers the unit: `kind` (`unit`, `collection` or `namespace`), `object`, `holder`, `reason` and `since` (an RFC 3339 time in UTC). The field is not there when no manual lock covers the unit. It is separate from `lock`. |
| `collection` | The name of the collection. The field is not there when the unit has none. |
| `labels` | The labels of the unit, as an object of strings. The field is not there when the unit has no label. |
| `consoleUrl` | The URL of the page of the unit in the console. The field is not there when the server has no public URL, and not for a unit that is deleted. |

A Pulumi stack has its tags as labels. The server writes the labels to the
inventory in the same transaction as the tag change. An OpenTofu workspace has
no label yet.

The `consoleUrl` is `{public URL}/units/{unit ID}`. The public URL is the value
of `--public-url`. The path holds the unit ID, so a link stays valid after a
rename.

The list is in the order of the unit ID. It answers one page. The answer has
`nextPageToken` when a later page exists, and has no such field on the last
page. Send the value as `pageToken` to read the next page, with the same
namespace and the same filters. A `pageToken` from another query answers 400.

## Unit states

See [Check stacks and workspaces for queued jobs](../guides/unit-states.md) for an example.

A unit can have several states at the same time. The `states` field lists all
of them. No state is the winner. The list can show `awaiting-approval`,
`running`, `queued` and `locked`. You can filter by the other values in the table, but no unit
has those states yet.

A job shows `running` when its current phase has a live claim. Dispatch
alone does not count. The state disappears when the claim expires, even if
the job record still says `running`. If another runner takes over the same
phase, `since` keeps the start time of that phase.

For each wait, `since` is the time when the oldest current wait of that
kind started. A job leaves `queued` at dispatch. A job leaves
`awaiting-approval` when the required approvals arrive. If you cancel a job,
the unit keeps the state only if another job has it. A caller with
`unit:read` sees these times and states without job IDs or approval details.

| State | Meaning |
| --- | --- |
| `failed` | The latest change to end failed. |
| `state-not-stored` | The last apply did not store its final state. An open `final-state-missing` or `final-state-refused` change hold records it, separately from the tool lock. |
| `awaiting-approval` | A job of the unit waits for an approval. |
| `apply-needed` | A change is ready and nobody applied it. |
| `drifted` | The latest drift check found a difference. |
| `running` | A job of the unit runs. |
| `queued` | A job of the unit waits to start. |
| `locked` | A lock or a manual lock covers the unit. |
| `unknown` | The drift state of the unit is not known. |
| `in-sync` | The latest drift check found no difference. |

The list is in the order of this table. The order is the order of the badges
in the console. It does not rank the states. `state-not-stored` names a missing
or refused final state. It stays after the tool lock ends, until a person
reconciles the real resources and releases the hold. It is separate from
`locked`.

`locked` is in the list when the unit has a `lock` field, a `manualLock` field, or both.
This is true for a Pulumi stack with a running update, for an OpenTofu
workspace that holds a lock, and for a unit that a manual lock covers. The
`since` of `locked` is the earlier of the `since` of `lock` and the `since` of
`manualLock`. The server reads both fields from the same entry that it
returns. An unlock, the end of the update, or the end of the manual lock takes
`locked` away. A locked unit keeps its other states.

Send `state` to list only the units that have a state. A unit matches when it
has any of the values. The filter adds to the other filters: a unit must pass
all of them. The match is exact. The server does not change the case, trim
spaces or replace a separator, so `Locked` and `locked ` are not valid. The
server counts the values before it drops duplicates, so 10 values answer 400
also when they hold duplicates. The answer names the valid values.

```sh
printf 'Authorization: Bearer %s\n' "$DUSTPAN_TOKEN" | curl -H @- \
  "https://dustpan.example/api/dustpan/v1/namespaces/acme/units?state=locked"
```

A unit entry in the answer shows the state like this:

```json
{"states": [{"state": "locked", "since": "2026-10-20T09:30:00Z"}]}
```

## One unit by its ID

`GET /api/dustpan/v1/namespaces/-/units/{unit_id}` answers one unit entry with
the same fields as an item of the unit list. The path puts `-` in the place of
the namespace, because the unit ID is unique in the installation. Use it when a
client holds only a unit ID, for example from a `consoleUrl`.

The server answers 404 with `{"code": 404, "message": "unit not found"}` in
these cases:

- The unit ID is not known.
- The unit is deleted. Read a deleted unit from the list of deleted units.
- The caller has no `unit:read` on the unit.
- The caller has no `namespace:read` on the namespace of the unit.

The four answers have the same body. A caller cannot learn from the answer
whether a unit exists. The server answers 401 when the request has no valid
token.

```sh
printf 'Authorization: Bearer %s\n' "$DUSTPAN_TOKEN" | curl -H @- \
  "https://dustpan.example/api/dustpan/v1/namespaces/-/units/$UNIT_ID"
```

### Query values

| Name | Content |
| --- | --- |
| `label` | `key=value`. The unit must have the label. A client can send the name up to 10 times. A unit must have each label. |
| `reference` | A unit reference in the namespace of the path. A client can send the name up to 20 times. A unit must have one of the references. |
| `state` | A unit state, for example `locked`. A client can send the name up to 9 times. A unit must have at least one of the states. See [Unit states](#unit-states). |
| `pageSize` | The number of units in a page, from 1 to 500. The default is 100. |
| `pageToken` | The `nextPageToken` of the page before. |
| `at` | An RFC 3339 time, for example `2026-10-18T09:30:00Z`. It can have a fraction of 1 to 9 digits and an offset: `2026-10-18T11:30:00+02:00` gives the same view. The server rounds the time down to whole milliseconds. The list shows the units at that time. The view at a time has no pages. The answer holds `at` as an RFC 3339 time in UTC. The letters `T` and `Z` must be upper case. A leap second (`:60`) is not valid. A client can send the name at most once: the server answers 400 for more than one `at` value, an empty one included. One `at` with an empty value (`at=`) gives the plain list. For a time before 1970-01-01T00:00:00Z, the server answers 400 with a message that ends with `at must not be before 1970-01-01T00:00:00Z`. It answers 400 for a Unix time and for any other form. |

URL-encode the value of a query value: `&`, `#`, `+`, `%` and spaces. The
server splits a `label` value at the first equals sign, so `label=team=payments`
works. A label value cannot hold an equals sign.

A label key has 1 to 128 characters and a label value has 0 to 256
characters. Both use only letters, digits and `. _ : / -`, with no space. A
`label` value outside this form fails with 400 and the code
`request.invalid-query`. A label outside this form, for example a Pulumi stack
tag with a space, shows in the list, but a filter cannot select it.

With more than one `label`, the server reads the units that have the first
label, and checks the other labels on each of them. A query whose labels have
no unit in common answers an empty page, but it can take as long as a read of
every unit with the first label. Put the label with the fewest units first. A
`state` filter has no index of its own: the server reads the units in the
order of the unit ID and checks the lock state of each, so a page can read
every unit of the namespace when the locked units are fewer than a page.

The server answers 400 for a `label`, a `reference` or a `state` value that is
not valid, for more values than the limit, for a `reference` in another namespace, for a
`pageSize` outside the limits, for a `pageToken` that is not valid, and for a
filter or a `pageToken` together with `at`. The list of a `reference` filter
holds only the units that the caller can read. A reference of a unit that does
not exist and a reference of a unit that the caller cannot read give the same
answer: the unit is not in the list.

```sh
printf 'Authorization: Bearer %s\n' "$DUSTPAN_TOKEN" | curl -H @- \
  "https://dustpan.example/api/dustpan/v1/namespaces/acme/units?label=app=web&label=team=payments&pageSize=50"
```

## Release a change hold

The built-in SQLite and PostgreSQL stores support release by a person.
Both calls require the stable unit ID. Omit the query for a live unit.
The preview gives the namespace, the unit ID and all recorded openings.
For example, a workspace can have one opening after a restore.

```json
{"namespace":"acme","unit":"ws-1","changeHolds":[{"job":"job-a","reason":"restored","openedAt":"2026-12-01T10:00:00Z"}]}
```

If a change hold prevents the restore of a deleted unit, the server
returns `409 change-hold.held`. The error arguments give the namespace
and the stable unit ID in `namespace` and `unit`. If a job still runs,
wait for it to end.

For a deleted unit, copy `deletedAt` from the row with that unit ID in
`GET /namespaces/{namespace}/deleted-units`. Send the same query on the
preview and the release, for example `?deletedAt=2026-12-01T10:00:00Z`.
Check that the preview returns that exact time. A stale selection returns
`404`. Neither request falls back to a live unit. Release leaves the unit
in deleted inventory.

An opening with reason `unknown` has a code the server cannot read.
Check the job and its effects before you decide whether to release it.

Check the [effects of the interrupted change](../guides/runners.md#check-the-effects-before-another-change).
Send the distinct job IDs from the preview and a reason of 1 to 500 characters.
The server records the reason in the audit log. Keep secrets out of it.

```json
{"jobs":["job-a"],"reason":"The process stopped and the stored state matches the provider."}
```

The server checks the state gates for a forced unlock. A changed set of
jobs returns `409 change-hold.changed`. A live claim, another holder's lock
or a running job can also prevent release. Read the holds again after a
conflict or a lost response. Never retry a release blindly.

The release accepts an optional `Idempotency-Key` header. If you lose the
response, repeat the same request with the same key, query and body.
The server checks your permissions and the state gates again. A replay
of a successful release returns `204` and `Idempotent-Replayed: true`.
It does not release a new hold. A different reason or list of jobs
with the same key returns `422`.

## Declared followers

Use `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/dependents`.
You can use `-` for the namespace. A missing source or a source that you
cannot read gives 404.

The response has `scope: "declaredFollowers"` and `complete: false`.
It includes only direct declarations, even when the trigger is disabled.
An empty list does not show that a delete is safe.
The graph window starts at `since`. Declarations do not expire.
`truncated` indicates that the graph reached a limit. `hidden` counts
followers that you cannot read. `resourceCount` is the resource count
of the source in the inventory, or `null` if unknown.

Each item in `edges` gives the follower's `tool`, `namespace`, `unitID`
and `name`. It gives the edge `kind`, the evidence `declared` and the
last declaration update (`lastSeen`). The first observation time is unknown.
`blocking` is true for a normal stack delete. A forced delete can proceed.
The workspace DELETE operation is forced. A workspace that still holds
resources also needs the action `unit:delete-forced`.

## Error codes

Each error answer has the field `errorCode` and the header
`Cache-Control: no-store`. The codes are in
[Error codes of the tool-neutral APIs](tool-neutral-error-codes.md).
