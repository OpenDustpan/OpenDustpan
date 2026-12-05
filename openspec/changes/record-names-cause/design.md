## Context

A plan job or an apply job of a change order holds the origin
`changeorder.Origin` (the change order ID and the revision). The change order
records the discovery job that made it (`DiscoveryJob`) and its author, who
is the requester of the discovery job. So every value of the cause is
already stored once. This change shows the cause on two reads: the audit
entry of the job and the history item of the unit context.

## Decisions

1. **The audit cause is a block with a constructor.** `audit.Cause` has
   unexported fields. Only `audit.NewFanOutCause` makes one. It sets the
   reason `terragrunt run-all fan-out` itself, so no caller can write another
   reason. It refuses a block with an empty change order ID, a revision below
   1, an empty discovery job ID or an empty requester ID, with the NEW
   sentinel `audit.ErrInvalidCause`. So no store can write a partial cause.
   `audit.Entry` gets the field `Cause *Cause`. Nil writes no block and adds
   nothing to the hash, so the hash of every entry without a cause stays the
   same.
2. **The store reads the cause, the caller does not give it.** The job store
   writes the audit entry of a job of a change order in the transaction of
   the job write. In that transaction it reads the change order row by the
   origin of the job. When the row has a discovery job, the store calls
   `NewFanOutCause` with the change order ID, the revision, the discovery job
   ID, the author ID and the subject of the author. The service and the HTTP
   handler never build a `Cause`.
3. **The audit entry copies, the history read joins.** An audit entry is
   append-only and hashed, so it keeps the values of the time of the write,
   with the subject of the requester as a label. A history item stores no
   cause. The unit context reader joins the job of the item
   (`history.Actor.JobID`), its origin and its change order at read time, and
   shows the stable IDs. So the history cause cannot drift from the change
   order.
4. **No client field.** The job start request and the change order requests
   get no `cause` field. The strict decode refuses one with 400 and
   `request.body-invalid`.

## Contract

Go (`pkg/audit`):

```go
// ReasonRunAllFanOut is the reason of the cause of a fan-out job.
const ReasonRunAllFanOut = "terragrunt run-all fan-out"

// ErrInvalidCause means that a cause has an empty or bad field.
var ErrInvalidCause = errors.New("invalid audit cause")

// Cause names why a job ran: the change order and its revision, the
// discovery job that made the change order, and its requester.
type Cause struct {
    changeOrder      string
    revision         int
    discoveryJob     string
    requester        string
    requesterSubject string
    reason           string
}

// NewFanOutCause returns the cause of a job of a change order that a
// discovery job made. Errors: ErrInvalidCause (an empty ID, a revision
// below 1, a field with a hidden character or longer than
// MaxAgentFieldLen bytes).
func NewFanOutCause(changeOrder string, revision int, discoveryJob, requester, requesterSubject string) (*Cause, error)
```

The `Cause` getters return each field. `ComputeHash` writes the block with
length prefixes, after the origin block, only when `Cause` is not nil.

Audit API, `GET /api/audit/entries` and `GET /api/audit/entries/{sequence}`:
an entry with a cause shows

```json
"cause": {
  "changeOrder": "<id>",
  "revision": 1,
  "discoveryJob": "<job id>",
  "requester": "<principal id>",
  "requesterSubject": "<subject at write time>",
  "reason": "terragrunt run-all fan-out"
}
```

An entry without a cause has no `cause` key.

Unit context, `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/context`:
`objectcontext.HistoryItem` gets `Cause *HistoryCause` (`json:"cause,omitempty"`)
with `changeOrder`, `revision`, `discoveryJob`, `requester` and `reason`.

Schema (SQLite and PostgreSQL), the audit entries table, nullable columns:

| Column | SQLite | PostgreSQL |
| --- | --- | --- |
| `cause_change_order_id` | `TEXT` | `uuid` |
| `cause_revision` | `INTEGER` | `integer` |
| `cause_discovery_job_id` | `TEXT` | `text` |
| `cause_requester_id` | `TEXT` | `uuid` |
| `cause_requester_subject` | `TEXT` | `text` |
| `cause_reason` | `TEXT` | `text` |

A check constraint requires all six columns set or all six null.

No new error code. No new route.

## Layers (defense in depth)

| Layer | Guard | Hostile test (removal test) | Denial entry |
| --- | --- | --- | --- |
| HTTP handler | The strict decode refuses a `cause` field in a job start request. | `TestStartRefusesClientCause` sends a start request with a forged `cause` straight to the handler. | The refused start writes an audit entry with the outcome `failure` and no cause. |
| constructor | `NewFanOutCause` refuses an empty ID, a revision below 1 and a hidden character, and sets the reason itself. | `TestNewFanOutCauseRefuses` (table of partial and hostile values). | Not a request: the store write fails and writes no entry (see the store row). |
| store | The store reads the cause from the change order row of the origin, in the transaction of the entry. A job with no origin, or a change order with no discovery job, gets no cause. | `TestStoreCauseFromOriginOnly` gives the store a job whose spec names an origin of another change order and checks the cause of the real row. | `TestStoreCauseRefusalAudited`: a change order row with a partial cause makes the job write fail, and the store writes the refusal entry. |
| check constraint | The table refuses a row with some cause columns set and some null. | `TestCauseColumnsAllOrNone` inserts a partial row straight into each dialect. | Not a request: the insert fails. |
| hash | The cause block is in the hash, so a changed cause fails the chain check. | `TestCauseInHash` changes one cause field of a stored entry and runs the chain check. | The chain check reports the entry. |

## Risks

- The change order core is not on main. This change cannot land before it.
- An entry written before this change has no cause columns. No tag shipped
  the audit table, so no upgrade code is needed.
