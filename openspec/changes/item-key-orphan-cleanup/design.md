## Approach

`secret.ItemKeyBlobs.Garbage` holds the rule: which key blobs are garbage. The new package `internal/itemkeycleanup` calls it for each namespace and deletes the result. `pkg/dustpan` wires the schedule.

One run, for each namespace:

1. Read the namespace again. When another installation is its primary, go to the next namespace: the records here can be older than the blobs.
2. Ask the authorizer for `namespace:clean-up-item-keys` on the namespace. A denial writes an entry that names the cause, and the run goes to the next namespace.
3. Read the clock of the database, and read the garbage at that time. The run fails when the clock of the server differs too much. The rule then measures the clock of the blob store with a probe.
4. Take the lease of the blob deletes for one batch of at most 100 keys. A backup or a restore refuses it, and the run stops for all namespaces.
5. Under the lease, check the primary installation again and append the audit entry of the batch under the fence of the namespace.
6. Under the lease, ask the store again which keys of the batch have no record, and delete these.
7. Release the lease.

One run deletes at most 1,000 blobs in each namespace. The next run goes on.

## Structure that prevents the bug class

The bug class is: the cleanup deletes the key of an item that exists. Then nobody can open that item again.

- **An answer that is missing keeps the blob.** The port returns the blobs that have no record, not the ones that have one. A lost row, or an answer for another blob, never makes a blob garbage. `Garbage` also refuses an answer that names a blob it did not ask about.
- **A namespace that the store does not know is an error.** Without this, a read of a wrong or empty database would make each blob an orphan.
- **The delete reads the records itself.** `DeleteGarbage` asks the store again before its first delete. So no caller deletes from an old answer.
- **The built-in stores must have the port.** It is part of `dustpan.StorePorts`, so a store without it does not compile.

The second read is needed. A restore can start and end between step 3 and step 4, and its rows can name a blob that was an orphan before. After step 4 no restore can apply data until the lease ends. One limit stays, as for each delete under this lease: when the machine of the server is suspended between a check and a delete, a restore can start and end in that time, and the delete still runs after it.

## Security layers

Each layer stops a wrong delete alone.

| Layer | What it stops | Hostile test |
| --- | --- | --- |
| The grant | A run in a namespace that revoked it | `TestCleanupDenied` |
| The grace period | The blob of a write that can still commit | `TestItemKeyBlobsGarbageWaitsForTheCommit` at 24 hours |
| The clock of the database | A server with a wrong clock that sees a young blob as old | `TestCleanupDatabaseClock` |
| The probe of the clock | An age that is not certain | `TestCleanupClockSkew` |
| The names, before and under the lease | A blob that a record names, also after a restore | `TestCleanupReadsNamesUnderLease` |
| The lease | A delete while a backup or a restore runs | `TestCleanupHeld` |
| The view of the namespace | A key of another namespace or of another family | `TestCleanupHostileListing` |
| The end of the lease context | A slow batch that deletes after the lease | `TestCleanupStopsWithItsLease` |
| The primary installation, before the listing and in each batch | A run on a store that lacks the newest records of the namespace | `TestCleanupNotHome`, `TestCleanupMovesBetweenBatches` |
| The failover version, compared in each batch, and the fence of each entry | A run that goes on with what it read before a restore or a failover | `TestCleanupEntryFails`, `TestCleanupMovesBetweenBatches` |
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

Audit entry: action `namespace:clean-up-item-keys`, object the namespace, subject `housekeeping:item-key-cleanup`, kind `change`. The reason of a success is `item key blobs with no record, older than 24h0m0s: N to delete`. Each batch of at most 100 blobs has its own entry. When a batch deletes fewer, a second entry has the reason `item key cleanup stopped: ` with the count: `M of N deleted, the others have a record now`, `at least M of N deleted` after an error, or `0 of N deleted` when the store answered the first entry with an error. A denied entry names its cause: no grant, the IP allowlist, or a decision that failed. The entries hold no blob key.

Output of the durable step, in JSON:

```json
{"namespaces": 3, "deleted": 2, "denied": 0, "notHome": 0, "failed": 0, "held": false, "capped": false}
```

## Next to it

- `delete-redacted-content-in-live-store` deletes the key blobs of shredded records and adds its own purpose. Both changes edit the list of purposes and the number of roles. The one that lands second merges the lists.
- `key-encryption-key-rotation` will leave the old blob of a rewrapped key with no record. Its age counts from its own write, so this cleanup can delete it in the next run after the rewrap. That change must keep the old blob named until no reader uses it. Its task list gets a note.

## Alternatives

- **An intent row before the blob write.** The deadline of the write already bounds the age, so the row adds a write to each create and removes no check.
- **A setting for the period.** The decision gives one number. A setting would let a person go against it.
