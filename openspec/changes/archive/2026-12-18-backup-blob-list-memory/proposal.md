---
version: 1
---

Issue: #3687.

## Problem

**Persona: operator.** An operator backs up an installation that holds many job log chunks, or restores one (a restore makes a backup first). The backup holds its blob list in memory more than once. Main already sorts in place, returns the collector slice without a clone and streams the manifest. Two copies stay: the set of added keys in the store collector, and the list of manifest entries that the copy returns. At 1,000,000 references the manifest stage peaks at 396 MiB and keeps a list of 76 MiB.

The user path does not change: `POST /api/dustpan/v1/backups` starts a backup, `GET /api/dustpan/v1/backups/{id}` shows it. No error, route or docs page changes, except one refusal (below) that the restore already makes.

## Evidence

- The collector keeps a set of every added key. Proof: `internal/store/blobrefs/blobrefs.go`, `Collector.added` and `Collector.add`.
- The copy builds a second list of the size of the blob list. Proof: `pkg/backup/service.go`, func `Service.copyBlobs` (`stored := make([]ManifestBlob, 0, len(ordered))`).
- A restore refuses a manifest that names one key with two contents, and its comment says the export refuses it too, which main does not do. Proof: `pkg/backup/restore_keys.go`, func `RestoreService.uniqueBlobs` ("Defense in depth: the export refuses a duplicate key too").
- The key of a log chunk and of a plan part belongs to one row; a registry file key is one for each namespace and content hash. Proof: `internal/store/blobrefs/blobrefs.go`, `Collector.Chunk`, `Collector.Plan`, `Collector.Release`.

## Fix boundary

- The collector keeps no set of the added keys. `Release` adds a registry file once for each namespace and content hash, with the set that it already keeps for the manifest entries.
- `orderBlobs` sorts the references, drops a reference that repeats a key with the same size, MD5 and seal flag, and refuses a key with another size, MD5 or seal flag with `ErrConflictingBlob`. The backup fails before the first copy and writes no manifest.
- `copyBlobs` writes the size and MD5 of the stored bytes into the reference of each copy and returns a view of the sorted list that leaves out the damaged blobs by index. The manifest streams from that view.

Out of scope: a SQL-side ordered stream of the references (the sorted list stays in memory once).

## Check

`go test -race ./internal/store/blobrefs ./pkg/backup/...`, and the benchmarks `BenchmarkManifestBlobs` (1,000,000 references) and `BenchmarkCollectorChunks` before and after, in the pull request body.

## ADR check

- ADR 30 (accepted, not owner-tagged; current rule: this ADR, with ADR 35, 38, 39, 41, 42, 151, 210, 218, 248, 281). Decision 6: "the key, size and MD5 of each blob. The backup compares each blob with the MD5 and size in the SQL data while it copies." The manifest keeps this shape: each key once, with its size and MD5. Decision 2: "It then copies each blob that the SQL data names." Unchanged. No conflict.

## Open questions

none

## Questions considered

- Does a refusal of a key with two contents break a backup that a restore can use today? No: a restore refuses a manifest that names one key with two contents (`uniqueBlobs`), and a backup that records no damage already stops at the reference whose size or MD5 does not match the live bytes (`copyPlainBlob`). Only the store rows can make such a snapshot; the error tells the operator to delete the row that names the key.
- Is the refusal audited? A backup failure is stored on the backup row with its error text, as every other backup failure (`Service.Run`). No new route.
- Does the owner comment on the issue need a SQL-side stream to remove the set? No: the sort that the backup already does puts two references of one key next to each other, so the drop needs no set. The SQL-side stream stays out of scope.
