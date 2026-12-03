## Context

The server must redact a secret from a job log, and prove it. The port `job.ArtifactStore` and its rules exist. Its store does not, so the route answers `job.unsupported` (see the proposal for the proof). This design adds the store, the two SQL tables of the redaction log, the record shape for earlier versions, the wiring and the action family.

## Decisions

1. **One adapter over existing ports.** `job.ArtifactStores` implements `job.ArtifactStore` over `RecordStore`, a new `job.RedactionStore`, `ArtifactBlobs`, `secret.ItemSealer` and `namespace` reads. It adds no method to `blob.Store`. Why no structure removes the need for the checks: the rules `CheckPlanRedaction` and `CheckLogRedaction` already are the one place of each rule. The adapter calls them and has no copy.
2. **The transaction lives in the SQL store.** The mark, the key shred, the redaction record and the audit entry need one transaction, so `RedactionStore` is a port of the job store with three methods. The adapter cannot make the transaction from smaller ports, because `ShredItemKey`, `AppendRedaction` and the audit append would be three transactions. The write of a log version is split in two transactions, with the blob writes between them (decision 4).
3. **Earlier versions live in the step record.** `StepRecord.Earlier []LogRef` holds the older versions, oldest first, and `LogRef.Replaces` holds the ID of the version that it replaced. One function, `job.LogVersionOf(step, id)`, searches `Log` and `Earlier`. `logOfRow` and `pkg/job/service_redact.go` both call it, so the two cannot disagree again. `job_logs` already holds one row for each version.
4. **Write order follows the recorder: reserve, write the blobs, commit.** The adapter cannot seal a chunk before the key record of the version exists, so `ReplaceLog` calls `ReserveLogVersion` first. It writes the version row (open, not current) and the key record in one fenced transaction. Then the adapter seals each chunk (each at most `MaxLogChunk`) and writes the chunk blobs. Last, `CommitLogVersion` confirms the chunk rows and moves the current log to `Earlier`, in one fenced transaction. A crash after the reserve and before the commit leaves a version that is not current. The current log does not change, and the artifact sweep removes the unnamed blobs. The older version stays readable until `Redact` commits.
5. **The key is shredded at commit.** The sealed blobs of the older version are unreadable at once. Deleting them is the shred operation of the history model, a separate change. Each shred target stays `pending`, and `Redact` answers the targets as the port documents.
6. **The family.** `identity.ActionUnitRedact: FamilyData` goes into `families` in `pkg/access/access.go`. The authorizer denies an action without a family to every grant holder, so this one line makes the stored grant of `admin` count. Why `data`: `RoleAdmin` holds `Actions(FamilyData)` only, `account-administrator` holds administration, data and delegation, and `site-administrator` holds every family (ADR 216). Only `data` reaches `admin` and so makes the stored grant of the namespace administrator count. `administration` would not reach `admin`. The owner chose the ADR 216 reading on 2026-11-15, so `account-administrator` and `site-administrator` also hold the action, as they hold `unit:purge`. No code defines who holds the action.
7. **Fail closed when a port is missing.** The wiring builds the store only when the blob store, the job store and the sealer exist. If one is missing, `Artifacts` stays nil and the route answers 422 `job.unsupported`, as today.

## Contract

Proposed Go signatures. Each error names the sentinel that the suite requires.

```go
// pkg/job
type ArtifactStores struct{ /* unexported */ }

func NewArtifactStore(c ArtifactStoreConfig) (*ArtifactStores, error)

type ArtifactStoreConfig struct {
	Records   RecordStore
	Redactions RedactionStore
	Blobs     *ArtifactBlobs
	Sealer    secret.ItemSealer
	Namespaces NamespaceReader
	Now       func() time.Time
}

// ArtifactStore (existing) is implemented in full:
//   Redact(ctx, history.Redaction, []string, audit.Entry, namespace.Fence) (history.Redaction, error)
//     (history.Redactor, pkg/history/redaction.go:261)
//   ReplaceLog(ctx, LogReplacement) (LogRef, error)
//   plus the methods of ArtifactReader.

// RedactionStore is the transactional side of the job store. It has three
// methods: the write of a log version is a reserve and a commit, because the
// adapter writes the sealed chunks between them.
type RedactionStore interface {
	// ReserveLogVersion writes the version row of the next log (open, not
	// current) and the key record of the version, in one fenced transaction.
	// It does not change the current log.
	// Errors: namespace.ErrFenced, ErrNotFound, ErrWrongState, secret.ErrItemKeyExists.
	ReserveLogVersion(ctx context.Context, p LogVersionReserve) (LogRef, error)
	// CommitLogVersion confirms the chunk rows of a reserved version and moves
	// the current log of the step to Earlier, in one fenced transaction.
	// Errors: namespace.ErrFenced, ErrNotFound, ErrWrongState (the version is
	// not reserved, or the current log is not the one that it replaces).
	CommitLogVersion(ctx context.Context, c LogVersionCommit) (LogRef, error)
	// RedactItem marks the item redacted, shreds its key, appends the record
	// and the audit entry, in one fenced transaction.
	// Errors: namespace.ErrFenced, history.ErrRedacted, history.ErrInProgress,
	// history.ErrLatest, ErrNotFound.
	RedactItem(ctx context.Context, r history.Redaction, targets []string,
		e audit.Entry, f namespace.Fence) (history.Redaction, error)
}

// pkg/job
type StepRecord struct { /* existing */ Earlier []LogRef }
type LogRef struct { /* existing */ Replaces string }
func LogVersionOf(s StepRecord, id ID) (LogRef, bool)
```

Stored schema, in the baseline of each dialect, in name order, timestamps in Unix milliseconds in `BIGINT`:

| Table | Columns | Keys |
| --- | --- | --- |
| `redactions` | `id`, `namespace_id`, `tool`, `unit_id`, `kind`, `item_id`, `cause`, `reason`, `actor_subject`, `actor_token_id`, `actor_job_id`, `item_key_id`, `audit_hash`, `blob_keys`, `redacted_at_ms` | primary key `id`; unique on `namespace_id, tool, unit_id, kind, item_id`; index on `namespace_id, tool, unit_id, redacted_at_ms, id` |
| `redaction_targets` | `redaction_id`, `ordinal`, `kind`, `ref`, `state` (`pending` or `done`), `done_at_ms`, `attempts`, `last_try_at_ms`, `last_error` | primary key `redaction_id, ordinal`; unique on `redaction_id, ref`; foreign key to `redactions` |

Each column stores one field of `history.Redaction` or `history.ShredTarget` (`pkg/history/redaction.go`), which `history.RedactionLog` reads and writes (task 2.2):

| Column | Purpose |
| --- | --- |
| `actor_subject`, `actor_token_id`, `actor_job_id` | The three fields of `history.Actor`: who redacted, by which token and from which job. They replace one `actor` column, so a record names the actor by stable IDs. |
| `tool` | The tool of the unit (`history.Redaction.Item.Unit.Tool`), as the ledger record names it. With `namespace_id` and `unit_id` it names the unit, so two tools that use the same unit ID stay apart. |
| `item_key_id` | The ID of the item key that the redaction shredded (`history.Redaction.ItemKey`). The record keeps the ID, never the key. |
| `audit_hash` | The hash of the audit entry that the redaction wrote. A restore copies it from the ledger. It is a hash, never content. |
| `blob_keys` | The keys of the content blobs that the shred operation deletes later. |
| `done_at_ms` | The time that `FinishShred` set. A second call keeps the first time. |
| `attempts`, `last_try_at_ms`, `last_error` | The state that `NoteShredFailure` writes and `RequeueShreds` keeps (it sets a target to pending and keeps the count). `last_error` is text for an operator: it holds no credential and no driver text. |

The `reason` column holds the reason of the person. No column holds the text that the person gave. The two tables join the portable backup list.

HTTP: no new route. The route `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/log-redactions` of the change `add-job-service-routes-start-1` keeps its request and response. Its 404 code is `job.not-found`. The job read shows `earlier` for each step, in the same JSON shape as `log`, time fields in Unix milliseconds named `...At` as the handler writes them today.

## Layers (ADR 250)

| Layer | What it does | Hostile test, sent to that layer alone |
| --- | --- | --- |
| Boundary (handler) | Rejects an empty match, a match over the size limit and a version ID that is not an ID. | Empty, huge and malformed IDs to the handler. |
| Service | Resolves the version through `LogVersionOf`, calls `CheckLogRedaction`, reads at most `MaxRedactLogBytes`. | A version of another job, of another namespace, a running step, an already replaced or redacted version. |
| Adapter | Takes the namespace ID from the resolved row, builds each blob key through the scope, checks the fence, and refuses the current version of a log with `history.ErrLatest` (`RedactItem`). | A fence of an old owner, a version row of another namespace, a blob key with `..`, the current version. |
| Store (SQL) | One transaction, placeholders only, the fence check in the transaction. | A failed audit insert in the middle: no row changes. |
| Authorization | `unit:redact` on the unit, checked at the route and again in the service. | A `writer`, a `viewer`, `job:read-logs` only. Each fails when the family line is removed. |
| Fail closed | A missing port gives `job.unsupported`. A decode error of a record gives an error, not an empty version. | A store with no blob store wired. |

## Threat model

- Text of the match in the audit entry, a log line or an error: the entry holds the count, the hashes and the reason only. A test searches every audit field, the record JSON and the error text for the match.
- A caller picks a version of another namespace: the adapter takes the namespace ID from the row it resolved, never from the request.
- A second instance reads the shredded version from a cache: `ErrShredded` comes from the item key index, which every instance reads. The test reads through a second sealer.
- A crash between `ReplaceLog` and `Redact`: the retry rule (decision 3) redacts only the older version.
- A crash between `ReserveLogVersion` and `CommitLogVersion`: the reserved version is not current and the current log does not change. A retry reserves a new version.
- A very large log: the service reads at most `MaxRedactLogBytes`, the adapter holds one chunk.
- Replay of one request: the second call finds the older version redacted and answers 409.

## Failure modes

| Failure | Effect | Recovery |
| --- | --- | --- |
| Blob write fails in `ReplaceLog` | A reserved version exists and is not current. The current log does not change. | The caller retries. The sweep removes unnamed blobs. |
| Transaction fails in `ReserveLogVersion` or `CommitLogVersion` | No new current version | The caller retries. |
| `RedactItem` fails after `CommitLogVersion` | Next version exists, older version readable | A retry redacts only the older version. |
| Fence moves | `namespace.ErrFenced`, nothing written | The caller reads the namespace again. |

## Risks

- The change is large. Group 2 (the SQL redaction log) can land first as its own pull request, because group 3 and the later groups depend on it and it depends on nothing else.
- The change depends on the archive of `add-job-service-routes-start-1`, because the delta `specs/job-actions` modifies requirements that the archive creates.
