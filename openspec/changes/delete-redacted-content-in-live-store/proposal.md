Issue: #6094 (the part for the live blob store). It also closes #1977 for a redaction.

## Why

**Persona: namespace administrator.** A token is in the log of a job, or a password is in an uploaded file. The administrator redacts the item. They expect that the server deletes the content.

Today the server marks the item and its key, and refuses each read. It does not delete a byte. The sealed content and the wrapped item key stay in the blob store. A person who can read the blob store and holds the key-encryption key can still open them. `docs/guides/jobs.md` says so: "It does not delete the encrypted bytes yet."

The user path that this change must make work:

1. **API.** The administrator redacts a log version. The answer has the field `deletion` with the state.
2. **API.** They read the job later. The redacted version shows `done` with a time, or `pending` or `refused` with a reason.
3. **API.** They list the blob keys of the redaction, to look for copies that the server cannot reach.
4. **Docs page.** The guide says what each reason means and which one command helps.

What the person may meet, and the command that helps:

| State and reason | What it says | The command that helps |
| --- | --- | --- |
| `pending`, `unreachable` | The blob store does not answer. The server tries again at the time in `nextTryAt`. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |
| `pending`, `backup-running` | A backup or a restore runs. The server deletes after it. | the same |
| `refused`, `old-versions-remain` | The bucket keeps old object versions, so the bytes are still there. An operator deletes the versions of the listed keys. | `GET /api/dustpan/v1/namespaces/{namespace}/redactions/{redaction_id}/keys` |
| `refused`, `delete-refused` | The store refuses the delete, for example with an object lock or a missing permission. | the same |
| `pending`, `not-allowed` | The server principal has no grant on the namespace. | `POST /api/server/namespaces/{namespace}/grants` with the role `housekeeping-history-shred` |

Evidence for the claims above:

- No code deletes the content. `rg -l 'ListPendingShreds|FinishShred|RequeueShreds' --glob '*.go' pkg internal cmd | rg -v '_test.go|internal/db/'` lists only `pkg/history/redaction.go`, the two store adapters and the test suites `internal/history/historytest`. No service and no schedule calls them.
- A log redaction stores no blob key. `pkg/job/service_redact.go:238` has `Blobs: nil`.
- An uploaded file set has the same gap: `openspec/changes/cli-driven-remote-execution/tasks.md`, task 2.6c.

## What Changes

- A redaction of a stored plan, a job log version or a file set stores the exact keys of its blobs. The store reads them in the transaction of the redaction. No caller can pass a key.
- After the commit, the server deletes the wrapped item key and then the content from the live blob store. It tries again until the store shows no copy.
- The state of the delete, its reason and its next try are in the API, in the audit log and in a metric.
- A new housekeeping principal `housekeeping:history-shred` does the work with a stored grant on each namespace.

Out of scope:

- The delete in backup targets, and the ledger objects there. A later change builds them on this one.
- The purge of a stack or a workspace. It has its own record and its own delete.
- The redaction of a state item. The stores refuse it today.
- Old object versions in a bucket with versioning. The server says that they remain and does not delete them.
- The upload route and the redaction route of a file set. They are in `cli-driven-remote-execution`.

Depends on:

- #6298: the record of a file set. This change replaces the part of its task 2.6c that deletes the content of a redaction.

Next to it: #6092 (a restore applies redactions). The one that lands second adds the call of `RequeueShreds` for the live store after the swap.

## Usability

- One redaction can need several tries. The state is in the job, so the person does not need the audit log.
- `refused` needs a person. The answer names the reason, and the guide names the command.
- A redaction cannot be undone. A leaked secret must still be changed: a runner, a person or an older backup can hold a copy.

## ADR check

**ADR 151: Redaction, and an item key for each history item** (owner-tagged: "The owner approved every decision of this ADR on 2026-10-17").

- Decisions that apply: 4, 8, 11, 15, 16, 18 and 22.
- Changed by: ADR 154, ADR 210, ADR 217, ADR 220, ADR 384, ADR 420. None of them changes decision 16.
- Quote (decision 15): "the item key ID, the content blob keys, and one shred row for the live blob store and for each backup target"
- Quote (decision 16): "It deletes the key blob and the content blobs from the live blob store."
- Quote (decision 16): "A target that does not answer stays pending. The operation tries again with a back-off and counts the failure in a metric."
- Effect: this change builds steps 1, 2 and 4 of decision 16 for the live blob store. A running backup ends a try, so the delete waits for it.
- Conflict: none.

**ADR 199: File sets** (owner-tagged: the owner accepted option A of RFC 74).

- Decision that applies: 9.
- Changed by: ADR 286, ADR 310. None of them changes decision 9.
- Quote: "A redaction shreds the item key and deletes the tar file. It keeps the manifest."
- Effect: the content of a file set is one blob. The manifest stays in SQL.
- Conflict: none.

**ADR 220: Isolation between namespaces on shared infrastructure** (owner-tagged).

- Decisions that apply: 7 and 8.
- Quote: "Each blob key of a namespace starts with `namespaces/<namespace ID>/`."
- Effect: the delete refuses a key outside the directory of the namespace ID of the record.
- Conflict: none.

**ADR 384: The roles that hold unit:redact** (owner-tagged). This change gives nobody `unit:redact`. The new role holds one new action. Conflict: none.

**ADR 72: Scale out on one database with durable operations** (not owner-tagged). The delete runs as a schedule on one instance at a time, and a try of the request can overlap it. The design covers two instances. Conflict: none.

**ADR 250: Defense in depth for security code** (not owner-tagged). `design.md` lists each layer and its hostile test. Conflict: none.

## Open questions

Open questions: none. The questions that were considered:

- **Is one blob used by two items?** No. A plan part, a log chunk and a tar file each have a key with the ID of their item and a new random part for each write. No key comes from the content. The check `NamedByAnother` stays as a second layer.
- **Content or key first?** The key. Without the key, the content cannot be opened. If the delete of the key fails, the server still deletes the content.
- **Mark or delete first?** The mark. The other order can lose a log that nobody redacted.
- **Does the request wait for the delete?** At most 10 seconds. The redaction is stored before, so the answer is 200 also when the delete fails.
- **Who may see the keys?** A holder of `namespace:read-audit`. A key holds IDs only.
