## Approach

`secret.ItemKeyBlobs.Garbage` holds the rule: which key blobs are garbage. The new package `internal/itemkeycleanup` calls it for each namespace and deletes the result. `pkg/dustpan` wires the schedule.

One run, for each namespace:

1. Ask the authorizer for `namespace:clean-up-item-keys` on the namespace. A denial writes an entry, and the run goes to the next namespace.
2. Read the garbage. The rule first measures the clock of the blob store with a probe.
3. Take the lease of the blob deletes for one batch of at most 100 keys. A backup or a restore refuses it, and the run stops for all namespaces.
4. Before the first delete in the namespace, append the audit entry under the fence of the namespace.
5. Under the lease, ask the store again which keys of the batch have no record, and delete these.
6. Release the lease.

One run deletes at most 1,000 blobs in each namespace. The next run goes on.

## Structure that prevents the bug class

The bug class is: the cleanup deletes the key of an item that exists. Then nobody can open that item again.

- **An answer that is missing keeps the blob.** The port returns the blobs that have no record, not the ones that have one. A lost row, or an answer for another blob, never makes a blob garbage. `Garbage` also refuses an answer that names a blob it did not ask about.
- **A namespace that the store does not know is an error.** Without this, a read of a wrong or empty database would make each blob an orphan.
- **The delete reads the records itself.** `DeleteGarbage` asks the store again before its first delete. So no caller deletes from an old answer.
- **The built-in stores must have the port.** It is part of `dustpan.StorePorts`, so a store without it does not compile.

The second read is needed. A restore can start and end between step 2 and step 3, and its rows can name a blob that was an orphan before. After step 3 no restore can apply data until the lease ends.

## Security layers

Each layer stops a wrong delete alone.

| Layer | What it stops | Hostile test |
| --- | --- | --- |
| The grant | A run in a namespace that revoked it | `TestCleanupDenied` |
| The grace period | The blob of a write that can still commit | `TestItemKeyBlobsGarbageWaitsForTheCommit` at 24 hours |
| The probe of the clock | An age that is not certain | `TestCleanupClockSkew` |
| The names, before and under the lease | A blob that a record names, also after a restore | `TestCleanupReadsNamesUnderLease` |
| The lease | A delete while a backup or a restore runs | `TestCleanupHeld` |
| The view of the namespace | A key of another namespace or of another family | `TestCleanupHostileListing` |
| The fence of the entry | A run in a namespace that moved to another installation | `TestCleanupEntryFails` |
| The entry before the delete | A delete with no record | `TestCleanupEntryFails` |

## Contract

Port, in `pkg/secret`. It replaces the function type `ItemKeyBlobNamer`:

```go
// ItemKeyBlobRecords reads which item key blobs have a committed record.
type ItemKeyBlobRecords interface {
	// UnnamedItemKeyBlobs returns the blobs of blobs that no committed
	// record names. It returns ErrInvalidItemRef for more than
	// MaxItemKeyBlobPage blobs and for a blob of another namespace than ns,
	// and namespace.ErrNotFound for a namespace that the store does not hold.
	UnnamedItemKeyBlobs(ctx context.Context, ns namespace.ID, blobs []ItemKeyBlob) ([]ItemKeyBlob, error)
}

func (b *ItemKeyBlobs) Garbage(
	ctx context.Context, ns namespace.ID, records ItemKeyBlobRecords, now time.Time,
) ([]blob.Key, error)

// DeleteGarbage reads the records again and deletes the blobs that still have
// none. The caller holds the lease of the blob deletes.
func (b *ItemKeyBlobs) DeleteGarbage(
	ctx context.Context, ns namespace.ID, records ItemKeyBlobRecords, keys []blob.Key,
) (int, error)
```

A shredded record still names its blob.

Stored schema: no new table and no new column. The baseline of each dialect gets one row for the principal `prn-housekeeping-item-key-cleanup`.

API: `GET /api/dustpan/v1/settings` gets the read-only item `itemKeys.orphanGrace`: kind `string`, value `24h0m0s`, source `default`, `databaseLayer` false. A `PATCH` of it answers 409 `settings.static-only`.

Audit entry: action `namespace:clean-up-item-keys`, object the namespace, subject `housekeeping:item-key-cleanup`, kind `change`. The reason of a success is `item key blobs with no record, older than 24h0m0s: N to delete`. When the run deletes fewer, a second entry has the reason `item key cleanup stopped: M of N deleted`. The entries hold no blob key.

Output of the durable step, in JSON:

```json
{"namespaces": 3, "deleted": 2, "denied": 0, "failed": 0, "held": false, "capped": false}
```

## Next to it

- `delete-redacted-content-in-live-store` deletes the key blobs of shredded records and adds its own purpose. Both changes edit the list of purposes and the number of roles. The one that lands second merges the lists.
- `key-encryption-key-rotation` will leave the old blob of a rewrapped key with no record. Its age counts from its own write, so this cleanup can delete it in the next run after the rewrap. That change must keep the old blob named until no reader uses it. Its task list gets a note.

## Alternatives

- **An intent row before the blob write.** The deadline of the write already bounds the age, so the row adds a write to each create and removes no check.
- **A setting for the period.** The decision gives one number. A setting would let a person go against it.
