## Context

The first registry slice deletes staged files only during a later stage in the same namespace. A namespace that uploads once keeps its files. A refused publish leaves content blobs with no reference. The change adds one installation task. The age is fixed at 24 hours in code.

## ADR check

The [proposal](proposal.md#adr-check) records the decisions for the sweep, the claim and the audit log.

## Decisions

1. **One hold table orders a publish and a delete.** A content key is the hash of its bytes. So a publish can find a blob that no release names, trust it, and store a release that names it while a sweep deletes it. `registry_blob_holds` has one row for each namespace ID, content hash and holder, with a purpose (`publish` or `delete`) and an end time on the database clock. Each transaction that reads or writes a hold checks the fence and locks the namespace row (PostgreSQL) or holds the write lock (SQLite). So for one blob either the publish or the delete comes first.
2. **The publish side.** Provider, module and plugin publishes go through one function: hold each hash of the release, copy the files, store the release. The store refuses a new release when the publish does not have a live hold on each hash that the release names (`ErrHoldEnded`), and ends the holds in the same transaction. The hold ends after 30 minutes, the deadline of a write attempt. A repeat of a stored release needs no hold: the release row already keeps the blobs.
3. **The delete side.** For each candidate the sweep first takes a blob delete lease (`blobguard`). Then one transaction checks the maintenance state, the fence, the namespace ID of the key, the live claim of the run, the live publish holds and the release rows. It then adds a delete hold and the audit entry. Only after its commit the blob store deletes the blob. The sweep ends the hold when the blob store reports success. After a failure or a crash the hold ends by itself after 1 hour. The context of a delete ends after 30 seconds, so no delete runs when its hold ends. A second delete of the same blob can run at the same time: both keep a publish back.
4. **The reference rule reads text.** A release row names a hash when the hash is in the text of one of its four columns: the checksums file, the signature, the archives and the stored files. A row that does not decode still keeps its files.
5. **A publish that meets a delete waits 5 seconds.** Then it answers 503 `registry.publish-busy`. The staged files stay for the errors that ask for the same request again. Each other result deletes them, as before.
6. **One scheduled sweep.** One schedule starts one durable run each hour in the worker component. The run reads the namespaces from the database, in the order of their IDs, and never lists the root of the blob store. For each namespace it walks the content keys and then the staging keys, page by page. It stores the last key of each page as its cursor, with the claim. A takeover resumes after the cursor. A run stops after 30 minutes, and the next run continues.
7. **Age.** 24 hours for staged files and for content blobs, on the clock of `blob.SweepNow`. A blob with no modification time stays.
8. **Backup and restore.** The hold table and the cursor are emptied tables: a backup leaves them out and a restore empties them.

## Structure

`registry.BlobHold`, `registry.SweepKey` and `registry.BlobDelete` have unexported fields and one constructor each. `ParseSweepKey` accepts only a staged upload or a content blob of the given namespace ID, so no other key reaches a delete. The zero values are refused.

## Risks

- A reference check that misses a column deletes a live blob. The conformance suite sends a delete of each file of a release.
- A full listing of a large store stalls the run. A page bounds each step, and the cursor keeps the place.
- Two instances run one tick. The claim check in the transaction of each delete keeps one winner.
- A delete with an unknown end keeps a publish of the same content back for at most 1 hour.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| domain type | A delete takes only a key that `ParseSweepKey` read. | TestParseSweepKey |
| port adapter | The delete transaction checks the namespace ID, the claim, the holds and the release rows. | TestRegistryBlobHolds, in both adapters |
| port adapter | The publish transaction checks the live hold on each hash. | TestRegistryBlobHolds/a_publish_needs_a_live_hold |
| service, publish | A publish holds the blobs before it looks at a content key. | TestPublishHoldsBlobsWhileItStores |
| service, sweep | The sweep authorizes its principal, checks the age and holds a blob delete lease. | TestSweepRules, TestSweepDenied, TestSweepClock and TestSweepStopsWhileHeld in `internal/registry/sweep` |

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Listing page | 1000 | keys at most | one step of the sweep |
| Staged file lifetime | 25 | hours after its write, when each run ends in its time bound | each namespace |
| Wait of a publish | 5 | seconds at most in one request | one publish that meets a delete |
| Delay of a publish by a crashed delete | 1 | hour at most | one content hash |

## Threat model

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Server process to blob store | T | The sweep deletes a blob of another namespace or of another feature. | boundary check | `ParseSweepKey` accepts two key forms of one namespace ID. | TestParseSweepKey |
| Server process to blob store | T | The sweep deletes a blob that a release names. | authorize at point of use | The delete transaction reads the release rows and the holds under the namespace lock. | TestRegistryBlobHolds/a_publish_and_a_delete_at_one_time |
| Server process to blob store | T | A publish stores a release whose blob a delete removed. | fail closed | The publish transaction needs a live hold on each hash. | TestRegistryBlobHolds/a_publish_needs_a_live_hold |
| Server process to SQL database | T | An instance that lost its claim deletes. | authorize at point of use | The delete transaction locks the operation row and checks the claim. | TestRegistryBlobHolds/a_delete_under_a_claim_that_is_not_live |
| Server process to SQL database | T | The delete runs under the fence of another namespace. | authorize at point of use | The namespace ID of the key must be the ID of the fenced namespace. | TestRegistryBlobHolds/a_delete_under_the_fence_of_another_namespace |
| Server process to SQL database | R | A delete leaves no record. | fail closed | The audit entry is in the transaction that allows the delete. | TestRegistryBlobHolds/a_delete_with_a_bad_argument |
| Client to server process | D | A client keeps a request open during a slow delete. | limit | The publish waits 5 seconds at most. | TestPublishDuringDeleteKeepsStagedFiles |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Delete transaction | The database fails or the claim is lost | The next run | Blob kept, no hold, no entry |
| Store delete | The blob store fails | The next run | Blob kept, delete hold until 1 hour passed, entry written |
| End of the hold | The database fails after the store delete | None needed | No blob, delete hold until 1 hour passed |
| Publish copy or store | Any error | The client | Holds released, or ended after 30 minutes |
| Page listing | The blob store fails | The durable step, with backoff | The walk continues with the next namespace and clears the cursor at the end |
| Takeover | The claim ends during a run | The new holder resumes from the cursor | The old holder deletes nothing more |
