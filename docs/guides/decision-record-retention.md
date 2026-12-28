# Decision record retention

This guide tells you how the server keeps and deletes the decision records of
state writes.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

## What the server records

Each state write is one evaluation of the decision point `state.write`. This
includes each lock request of the OpenTofu CLI on a workspace that is not
locked. The server writes one decision record for each evaluation, also when no
gate and no access limit exists. A user with the right grant reads the records
through the record read route. See
[Gates and access limits on state writes](state-write-gates.md).

A lock request on a workspace that is already locked asks no gate and writes no
record. The server answers 409. So `-lock-timeout` retries on a held lock add
no record.

## Why the records grow

A record of `state.write` lives for the decision record retention. With the
default `0`, the server keeps the records forever, so the table of decision
records grows with each lock request. With a period, the sweep deletes the
expired records about once an hour, so the table holds the records of the
period.

## The retention setting

The installation setting `decisionRecords.retentionHours` holds the retention
period in whole hours.

| Value | Meaning |
| --- | --- |
| `0` | Keep decision records forever. This is the default. |
| `24` to `87600` | Keep decision records for this many hours (up to 10 years). |

The server refuses any other value with 400: a sign, a space, a leading zero, a
fraction, an exponent, a text, or a number below 24 or above 87600. The minimum
of 24 hours stops a typo. It is not a legal minimum.

Read the effective value and its source:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- https://dustpan.example.com/api/dustpan/v1/settings
```

The item `decisionRecords.retentionHours` has the value `0` and the source
`default` until someone changes it. Change it with a merge patch. The value is a
JSON number. Send the revision of your read in `If-Match`, and a new
`Idempotency-Key`:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X PATCH -H @- \
  -H "Content-Type: application/merge-patch+json" \
  -H "If-Match: $ETAG" -H "Idempotency-Key: $(uuidgen)" \
  -d '{"decisionRecords.retentionHours":8760}' \
  https://dustpan.example.com/api/dustpan/v1/settings
```

Each change writes one audit entry that names the key, the old value and the
new value. A change to a shorter period, or from `0` to a period, deletes
evidence sooner, so it counts as a change that reduces security. See
[A change that reduces security](../reference/settings-api.md#a-change-that-reduces-security).
A change to a longer period, or to `0`, does not.

The setting prunes decision records only. It never deletes or changes an audit
entry.

## Which period to choose

- PCI DSS v4.0.1 requirement 10.5.1 asks an operator in its scope to keep audit
  log history for at least 12 months, with the last 3 months available for
  immediate analysis. In that scope, set at least `8760`.
- The GDPR storage limitation principle asks an operator to keep personal data
  no longer than the purpose needs. A decision record names a principal and a
  unit. If the records hold personal data, set a period and do not keep them
  forever.

The server cannot know which rules apply to you, so the default keeps the
records and does not delete them.

## The prune method

The Go port `gate.Records` has the method `PruneExpired`. The sweep of the
server calls it. An embedder that uses the SDK can call it too, with a request
from `gate.NewPruneRequest`. The request holds:

- A cutoff time. It must be set.
- A batch size from 1 to 1000.

The method deletes, in one transaction, at most the batch size of records of the
namespace that have these properties:

- The decision point is `state.write`.
- The time of the record is before the cutoff.

It deletes the records with the lowest IDs first, and returns the IDs that it
deleted. The caller gives an audit entry, and the method writes it in the same
transaction, also when no record matches, with the change `pruned` and the
count of the records that the call deleted. A record of another decision point, a record at or after the cutoff and
a record of another namespace stay. If the call fails, it deletes nothing and
appends nothing.

The method takes the cutoff from its caller. It does not read
`decisionRecords.retentionHours`, and it holds no timer and no lease. The
schedule of the sweep holds the timer and the lease.

## The sweep

A server process with a durable store prunes the records about once an hour.
The name of the schedule is `decision-record-prune`. One server process claims
each tick of the schedule, so two server processes on one database never
delete at the same time. A server without a durable store runs no prune.

Each run reads `decisionRecords.retentionHours`:

- The default `0` keeps the records forever. The run deletes nothing and
  writes no entry.
- A period deletes the records that are older than the period, in each
  namespace, in batches of up to 1000 records. A change to a shorter period
  takes effect at the next run, within the hour.

A run starts at most 100 batches across all namespaces, with up to 1000 records
per batch. Even a short batch counts. Probing an empty namespace costs no batch.
The run stops at the batch limit or after 10 minutes and logs the reason. The
next run continues with the records that stay. A namespace whose fence is stale is
skipped and named in the log. The next run tries it again.

## The audit entries of the prune

The prune writes one audit entry for each batch that it deletes. The entry has
the action `decision-record.pruned` and the actor `@server`. It sits in the
namespace of the records, and it names that namespace in the change
`namespace` and the count of the deleted records of the batch in the change
`pruned`. A namespace with no expired record writes no entry.

List the entries of the namespace of the records:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- \
  "https://dustpan.example.com/api/audit/entries?organization=acme"
```

Each entry of the prune names the action `decision-record.pruned`. The entries
of the changes of the setting are in the scope `@server`.

## Errors

- 503 with the code `gate.unavailable`: the decision record store cannot take
  the write during a state write. Check the health of the server with
  `opendustpan health --listen <address>`, then try the state write again.
