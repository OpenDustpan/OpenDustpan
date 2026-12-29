# 441. The start key of a source fetch names its snapshot

Status: accepted · 2026-12-22, by the project owner. It answers the question "Let the server retry a failed download of a commit". It keeps the other points of ADR 135 decision 2: the pack comes from the server, and two jobs on one commit share one snapshot.

Changes:

- Changes ADR 135 decision 2: the start key of the operation `source.fetch` is the ID of the snapshot, and not the snapshot key.

## Context

ADR 135 decision 2 starts one durable operation of the kind `source.fetch`
in the transaction of the job start, with the snapshot key as its start key.
The snapshot key names the namespace, the connection, the repository, the
commit and the hash of the source filter.

A start key is unique in the table of the durable operations, and no query
deletes a row of that table. So one start key can start one operation only.
With the snapshot key as the start key, no job could fetch the commit again in
two cases:

- The fetch failed for good. Then a person repairs the cause, for example the
  access of the connection, or pushes a commit that was missing.
- The server deleted the blobs of the snapshot after the retention of ADR 135
  decision 9.

## Decision

1. **The start key.** The start key of the operation is
   `source.fetch/<snapshot ID>`. The job start inserts the snapshot and starts
   its operation in one transaction. The store reads the end of the operation
   by this key.
2. **One live snapshot for each snapshot key.** A live snapshot is one that
   did not fail, and that the retention does not delete. A fetch whose
   operation ended with no result counts as failed. The database holds at most one for each namespace and
   snapshot key, with a unique index. A job start that finds a live snapshot
   uses it, and starts no operation. So two jobs on one commit with one source
   filter still share one snapshot and one fetch, also when they start at the
   same time.
3. **A new snapshot after a failure or a delete.** When the last snapshot of
   the key failed, or the retention deleted it, the next job start makes a new
   snapshot with a new ID, and starts a new fetch.

## Consequences

- A failed fetch never blocks a commit. A test shows it: a fetch fails, a
  person pushes the commit, and the next job has a new fetch.
- The snapshot of a failed fetch stays with its reason, for the jobs that
  used it, until the retention deletes it.
- A job start does not retry a fetch by itself. Each new fetch has a job that
  asked for it.
