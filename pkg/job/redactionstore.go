package job

import (
	"context"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// LogVersionReserve is the request of RedactionStore.ReserveLogVersion: the ID
// of the next version of the log of a step, and the version that it replaces.
type LogVersionReserve struct {
	// Namespace is the namespace of the job, and Fence is its fence.
	Namespace namespace.Name
	Fence     namespace.Fence
	// Job is the job of the step whose log it is.
	Job ID
	// From is the ID of the version that the new version replaces.
	From string
	// ID is the ID of the new version. It has the prefix LogVersionIDPrefix.
	ID string
	// Ref is the item key reference of the new version. NewKey makes its item
	// key in the write transaction, so the key record commits with the version
	// row.
	Ref    secret.ItemRef
	NewKey NewItemKeyFunc
}

// LogVersionCommit is the request of RedactionStore.CommitLogVersion: the
// reserved version with its final fields, and the chunk rows of its blobs.
type LogVersionCommit struct {
	// Namespace is the namespace of the job, and Fence is its fence.
	Namespace namespace.Name
	Fence     namespace.Fence
	// Job is the job of the step whose log it is.
	Job ID
	// From is the ID of the version that Next replaces. Next.Replaces is From.
	From string
	// Next is the reserved version, closed and not redacted. Next.ItemKey is the
	// key that ReserveLogVersion returned.
	Next LogRef
	// Chunks holds one entry for each chunk of Next, in order. The blob of each
	// chunk is stored. Each blob key must name a log blob of Job.
	Chunks []LogVersionChunk
}

// LogVersionChunk is one stored chunk of a log version that a commit names. The
// store records it as confirmed.
type LogVersionChunk struct {
	// SHA256 and Size are those of the plaintext of the chunk.
	SHA256 string
	Size   int64
	// Stored is the size and the MD5 of the sealed bytes that the blob store
	// holds under BlobKey. A backup compares the blob with it.
	Stored blob.Digest
	// BlobKey is the key of the blob, as LogChunkAttemptKey makes it.
	BlobKey string
}

// RedactionStore is the transactional side of the job store for the artifacts
// of a redaction: the write of a new log version, in a reserve and a commit,
// and the redaction of one item. Each method runs in one fenced transaction. An
// error changes nothing.
//
// The reads are on RecordStore. A SQL adapter implements this port in its own
// SQL and runs the conformance suite jobtest.RunRedactionStore.
type RedactionStore interface {
	// ReserveLogVersion writes the version row of the next log of the step that
	// holds p.From (open, not current) and its item key record, in one fenced
	// transaction. NewKey makes the item key in that transaction. The call does
	// not change the current log of the step. The job read does not show the
	// reserved version: it is not in StepRecord.Log and not in StepRecord.Earlier.
	// A reserved version that no commit follows stays unnamed, and the current
	// log stays as it is. It returns the reserved version: its ID, its item key
	// and Replaces, with the other fields zero.
	//
	// The retry rule: when the current version of the step already replaces
	// p.From, the commit of an earlier call ran. Then the call writes nothing,
	// returns that current version with a nil error, and the returned ID is not
	// p.ID. The caller then does not write blobs and does not commit, and it
	// redacts p.From only. When the returned ID is p.ID, the version is reserved
	// and the caller seals its chunks.
	//
	// It returns:
	//   - namespace.ErrFenced when p.Fence is stale, and nothing is written,
	//   - ErrNotFound for an unknown job, a job of another namespace, or p.From
	//     that is not a version of the job,
	//   - ErrInvalid when p.ID has no prefix of a log version, p.ID is p.From, or
	//     p.Ref does not name the version p.ID of the unit of the job,
	//   - ErrConflict when p.From is neither the current version of the step nor
	//     the version that the current version replaces, or when p.ID is
	//     reserved or stored already (the store does not make its key again),
	//   - history.ErrInProgress when p.From is open,
	//   - history.ErrRedacted when p.From is redacted,
	//   - secret.ErrShredded when the item key that NewKey makes is shredded.
	ReserveLogVersion(ctx context.Context, p LogVersionReserve) (LogRef, error)
	// CommitLogVersion confirms the chunk rows of the reserved version c.Next
	// and moves the current log of the step to the earlier versions of the step.
	// The reserved version becomes the current log. All of it is one fenced
	// transaction. The item key of c.Next must be the key that the reserve
	// made. It returns the stored version.
	//
	// A second commit of the version that is current already writes nothing and
	// returns that version with a nil error.
	//
	// It returns:
	//   - namespace.ErrFenced when c.Fence is stale, and nothing is written,
	//   - ErrNotFound for an unknown job, a job of another namespace, or c.From
	//     that is not a version of the job,
	//   - ErrInvalid when c.Next.Replaces is not c.From, c.Next has no ID with
	//     the prefix of a log version, c.Next is open or redacted, the chunk
	//     rows do not match c.Next.Chunks or are not confirmed, or a blob key
	//     is not a log blob of the job,
	//   - ErrTransition (the wrong state) when c.Next is not reserved for this
	//     job, when its item key is not the reserved key, or when the current
	//     version of the step is not c.From because the log changed after the
	//     reserve,
	//   - history.ErrRedacted when c.From is redacted.
	CommitLogVersion(ctx context.Context, c LogVersionCommit) (LogRef, error)
	// RedactItem redacts one log version or one plan of the job model, with the
	// contract of history.Redactor.Redact. The kind of r.Item decides which one:
	// secret.ItemKindJobLog or secret.ItemKindPlan. It checks the rule of
	// CheckLogRedaction or CheckPlanRedaction in the transaction, marks the item
	// redacted with the time r.At, shreds its item key, appends r with a pending
	// shred row for history.LiveTarget and for each name in targets, and writes
	// the audit entry e. The current version is the version that no later
	// version of its step replaces. The store finds the item by its ID in the
	// namespace, since r.Item names no job. A reserved version that is not
	// committed is not a version of the job, and a reserved plan that has no
	// part is not a plan: both are history.ErrItemNotFound. The mark of a plan
	// is in the plan row and in the plan of the job. The state of the job of the
	// plan decides the rule, and the unit of that job must be the unit of r.Item.
	//
	// It returns the stored record, with AuditHash set, and:
	//   - namespace.ErrFenced when f is stale, and nothing is written,
	//   - history.ErrItemNotFound when no version or plan of the namespace has
	//     the ID of r.Item, or when the job of the plan is of another unit,
	//   - history.ErrInProgress for a version that is open, and for a plan whose
	//     job has not ended,
	//   - history.ErrLatest for the current version when r.Cause is
	//     history.CauseRequest,
	//   - history.ErrRedacted with the stored record for an item that is
	//     redacted already,
	//   - audit.ErrInvalidEntry for an audit entry that does not validate.
	RedactItem(
		ctx context.Context, r history.Redaction, targets []string, e audit.Entry, f namespace.Fence,
	) (history.Redaction, error)
}
