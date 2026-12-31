Issue: #6094 (the part for the live blob store). It also closes #1977 for a redaction.

## Why

**Persona: namespace administrator.** A token is in the log of a job, or a password is in an uploaded file. The administrator redacts the item. They expect that the server deletes the content.

Today the server marks the item and its key, and refuses each read. It does not delete a byte. The sealed content and the wrapped item key stay in the blob store. A person who can read the blob store and holds the key-encryption key can still open them. `docs/guides/jobs.md` says so: "It does not delete the encrypted bytes yet."

The owner decision of 31 December 2026 governs this change. A redaction immediately blocks reads. The durable retry history stays across failures, server restarts and restores. The server verifies the removal of the live ciphertext and of the wrapped keys separately. The user sees **access removed**, **deletion pending** and **deleted from live storage** as distinct facts. Recording an attempt is not evidence that a deletion completed, and no live state or record implies that a backup copy was erased.

The user path that this change must make work:

1. **API.** The administrator redacts a log version. The redaction transaction marks the item and its item key, so each read fails at once (**access removed**). The answer has the field `deletion` with the state `pending` (**deletion pending**).
2. **API.** They read the job later. The item still shows **access removed**. While the live target is `pending` or `refused`, it shows **deletion pending** with the reason and, when one exists, the time of the next try. Only after a try verifies both the wrapped key and the content are gone does it show **deleted from live storage** with a time.
3. **API.** They list the blob keys of the redaction, to look for copies that the server cannot reach.
4. **Docs page.** The guide uses the three labels, says what each reason means, names the one command that helps, and says that backup copies and old object versions stay until their own deletion verifies them.

What the person may meet, and the command that helps:

| State and reason | What it says | The command that helps |
| --- | --- | --- |
| `pending`, `unreachable` | Deletion is pending. The blob store does not answer. The server tries again at the time in `nextTryAt`. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |
| `pending`, `backup-running` | Deletion is pending. A backup or a restore runs. The server deletes after it. | the same |
| `refused`, `old-versions-remain` | Deletion is pending and needs a person. The bucket keeps old object versions, so the bytes are still there. An operator deletes the versions of the listed keys. | `GET /api/dustpan/v1/namespaces/{namespace}/redactions/{redaction_id}/keys` |
| `refused`, `delete-refused` | Deletion is pending and needs a person. The store refuses the delete, for example because of a missing permission. | the same |
| `pending`, `not-allowed` | Deletion is pending. The server principal has no grant on the namespace. | `POST /api/server/namespaces/{namespace}/grants` with the role `housekeeping-history-shred` |

The guide gives the other reasons too: `invalid-record`, `no-keys`, `no-erase`, `still-used`, `upload-window`, `restore-running` and `time-limit`. `pending` and `refused` both show **deletion pending**; `done` shows **deleted from live storage**. **Access removed** is true from the redaction commit in each of these states.

Evidence for the claims above:

- No code deletes the content. `rg -l 'ListPendingShreds|FinishShred|RequeueShreds' --glob '*.go' pkg internal cmd | rg -v '_test.go|internal/db/'` lists only `pkg/history/redaction.go`, the two store adapters and the test suites `internal/history/historytest`. No service and no schedule calls them.
- A log redaction stores no blob key. `pkg/job/service_redact.go:238` has `Blobs: nil`.
- An uploaded file set has the same gap: `openspec/changes/cli-driven-remote-execution/tasks.md`, task 2.6c.

## What Changes

- A redaction of a stored plan, a job log version or a file set stores the exact keys of its blobs. The store reads them in the transaction of the redaction. No caller can pass a key. The same transaction blocks each read at once. This is **access removed**; it does not depend on a delete.
- After the commit, each durable try deletes the wrapped item key blobs and then the content blobs from the live blob store. Each try stores its attempt, new key blobs, failure reason, next try and progress in the same transaction as its audit entry. The history survives failures, server restarts and restores.
- A try reports **deleted from live storage** only after it verifies separately that the live store holds no content blob and no wrapped-key blob of the item. The state stays **deletion pending** after an attempt that did not verify both. An audit entry or a failed erase is not evidence of deletion.
- The state of the delete, its reason and its next try are in the API, in the audit log and in a metric. The API uses the labels **access removed**, **deletion pending** and **deleted from live storage** distinctly. A new read of the redaction record shows the state for each kind of item, also for a file set.
- Backup copies are separate. A live try, a live `done` state and a live audit entry never state or imply that a backup copy was erased. Backup targets keep their own state and retention.
- A new housekeeping principal `housekeeping:history-shred` does the work with a stored grant on each namespace.

The work lands in parts. This change is the plan and specification, with no code. #6338 adds the durable try state machine and the store methods that record each try on SQLite and PostgreSQL. Later parts add the reading and storage of the exact blob keys, the eraser adapters, the deletion service, schedule and request try, the API, documentation and end-to-end check, and the restore calls. A task that a part does not complete stays open.

Out of scope:

- The delete in backup targets, and the ledger objects there. A later change builds them on this one. Today a redaction of a log stores no row for a backup target, so that change must also add the missing rows for older redactions. This change never reports that backup copies were erased.
- The purge of a stack or a workspace. It has its own record and its own delete.
- The redaction of a state item. The stores refuse it today.
- Old object versions in a bucket with versioning. The server says that they remain and does not delete them.
- The upload route and the redaction route of a file set. They are in `cli-driven-remote-execution`.

Depends on:

- #6298: the record of a file set. This change replaces the part of its task 2.6c that deletes the content of a redaction.
- #6092: a restore applies redactions. This change defines the requeue rules: a restore that copied blobs requeues `@live` when it ends without a swap; the restore part adds the call after a swap unless #6092 already did. The change that lands second adds the remaining call and its test.

## Usability

- One redaction can need several tries. The state is in the job, so the person does not need the audit log. The job shows **access removed** while the delete is still pending, and changes to **deleted from live storage** only after verification.
- **Deletion pending** with a `refused` reason needs a person. The answer names the reason, and the guide names the command.
- The guide says that backup copies, old object versions and copies outside the live store do not follow the live state. A recorded attempt does not claim that any copy is gone.
- A redaction cannot be undone. A leaked secret must still be changed: a runner, a person or an older backup can hold a copy.

## ADR check

**ADR 151: Redaction, and an item key for each history item** (owner-tagged: "The owner approved every decision of this ADR on 2026-10-17").

- Decisions that apply: 4, 8, 15, 16, 18, 21, 28 and 29.
- Changed by: ADR 154 changes decisions 3, 8, 15, 28 and 29; ADR 210 changes; ADR 217 changes decision 2; ADR 220 changes decision 2; ADR 384 extends decision 29; ADR 420 extends decision 1. Chain to the end: ADR 154, 210, 217, 220, 238, 273, 286, 363, 384, 393, 394, 420, 426, 433.
- Current rule: this ADR, with ADR 154, 210, 217, 220, 384, 420.
- Quote (decision 15): "the item key ID, the content blob keys, and one shred row for the live blob store and for each backup target"
- Quote (decision 16): "It deletes the key blob and the content blobs from the live blob store."
- Quote (decision 16): "A target that does not answer stays pending. The operation tries again with a back-off and counts the failure in a metric."
- Effect: this change builds steps 1, 2 and 4 of decision 16 for the live blob store. A running backup ends a try, so the delete waits for it.
- Conflict: none.

**ADR 217: Customer-managed keys for each namespace** (owner-tagged: the title).

- Decision that applies: 18.
- Changed by: ADR 220 changes decision 18; ADR 420 changes decision 1. Chain to the end: ADR 220, 273, 286, 363, 393, 420, 426.
- Current rule: this ADR, with ADR 220, 420.
- Quote: "A shred deletes every blob under `item-keys/<item key ID>/` in the live store and in each target."
- Effect: the delete lists the blobs of the item key and erases each one, not only the blob that the record names.
- Conflict: none.

**ADR 154: History: seven gaps found before the implementation** (not owner-tagged).

- Decisions that apply: 8 and 9.
- Changed by: ADR 210 changes; ADR 238 changes decision 10.
- Current rule: this ADR, with ADR 210, 238.
- Quote (decision 8): "A record of another namespace answers 404, the same 404 as an unknown ID"
- Effect: the read of the redaction record follows both decisions, with the path of ADR 210.
- Conflict: none.

**ADR 199: File sets: snapshots of sources with no git commit** (owner-tagged: the owner accepted option A of RFC 74).

- Decision that applies: 9.
- Changed by: ADR 286 changes; ADR 310 extends decision 1. Neither changes decision 9.
- Current rule: this ADR, with ADR 286, 310.
- Quote: "A redaction shreds the item key and deletes the tar file. It keeps the manifest."
- Effect: the content of a file set is one blob. The manifest stays in SQL.
- Conflict: none.

**ADR 220: Isolation between namespaces on shared infrastructure** (owner-tagged: the title).

- Decisions that apply: 7, 8 and 20.
- Changed by: ADR 273 and ADR 393 change decision 12; ADR 286 changes; ADR 363 extends decisions 1, 2 and 3.
- Current rule: this ADR, with ADR 273, 286, 363, 393.
- Quote (decision 7): "Each blob key of a namespace starts with `namespaces/<namespace ID>/`."
- Quote (decision 8): "The view refuses each key outside its prefix with `blob.ErrOutOfScope`, before any call to the adapter."
- Effect: the delete goes through the view of the namespace, and the view gets the new method.
- Conflict: none.

**ADR 210: The tool-neutral API** (decision 6 is owner-tagged; it covers mutating routes, and this change adds none).

- Decisions that apply: 3 and 7.
- Quote (decision 7): "Action names: `<area>:<verb>`."
- Quote (decision 3): "An object of a namespace"
- Effect: both new reads are under `/api/dustpan/v1/namespaces/{namespace}/redactions/{redaction_id}`. The new action is `history:shred`.
- Conflict: none.

**ADR 370, ADR 394 and ADR 433: housekeeping principals and their grants** (owner-tagged: ADR 370 decisions 1 to 4, ADR 394 decisions 1 to 5).

- Changed by: ADR 394 changes ADR 370 decision 3; ADR 433 changes ADR 394 decision 1. Chain to the end: ADR 433.
- Current rule: ADR 370, with ADR 394, 433.
- Quote (ADR 370 decision 2): "Each housekeeping purpose has its own built-in service principal"
- Quote (ADR 394 decision 2): "Each sweep has its own narrow action"
- Quote (ADR 433 decision 1): "A new purpose that follows ADR 370 decision 2 and ADR 394 decision 2 adds its own role."
- Effect: one new purpose, one role on each namespace, and one new action.
- Conflict: none.

**ADR 384: The roles that hold unit:redact, and the action that a rejection needs** (owner-tagged).

- Changed by: ADR 394 extends. Chain to the end: ADR 394, ADR 433.
- Quote (decision 1): "No built-in role of a namespace or of a unit other than `admin` holds it"
- Effect: the new role does not hold `unit:redact`.
- Conflict: none.

**ADR 72: Scale out on one database with durable operations** (not owner-tagged).

- Decision that applies: 3.
- Changed by: ADR 73, 75, 103, 126, 151, 166, 240, 249, 280 and 298. None of them changes decision 3.
- Quote: "A schedule is a row."
- Effect: the schedule `history.shred` is such a row. A try of a request can overlap it.
- Conflict: none.

**ADR 250: Defense in depth for security code** (not owner-tagged).

- Decisions that apply: 3 and 4.
- Changed by: ADR 382 extends decision 3; ADR 396 extends decision 5.
- Quote (decision 4): "The test sends hostile input directly to that layer, as if every other layer had failed."
- Effect: `design.md` lists each layer and its hostile test.
- Conflict: none.

## Open questions

Open questions: none. The questions that were considered:

- **Is one blob used by two items?** No. A plan part, a log chunk and a tar file each have a key with the ID of their item. No key comes from the content. The check `NamedByAnother` stays as a second layer.
- **Content or key first?** The key. Without the key, the content cannot be opened. If the delete of the key fails, the server still deletes the content.
- **Mark or delete first?** The mark. The other order can lose a log that nobody redacted.
- **Does the request wait for the delete?** At most 10 seconds. The redaction is stored before, so the answer is 200 also when the delete fails.
- **Who may see the keys?** A holder of `namespace:read-audit`. The keys help an operator to look for copies in the bucket. The record without the keys needs `unit:read`, as ADR 151 decision 29 says.
- **Can a late upload bring a blob back?** For a plan part, yes: two uploads of one part have the same key. So a plan is `done` at the earliest 1 hour after its redaction. `design.md` gives the rule.
