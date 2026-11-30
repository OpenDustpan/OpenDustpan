package job

import (
	"context"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// LogVersionPut is the request of RedactionStore.PutLogVersion: the next
// version of the log of a step, and the version that it replaces.
type LogVersionPut struct {
	// Namespace is the namespace of the job, and Fence is its fence.
	Namespace namespace.Name
	Fence     namespace.Fence
	// Job is the job of the step whose log it is.
	Job ID
	// From is the ID of the version that Next replaces. Next.Replaces is From.
	From string
	// Next is the new version. The store sets Next.ItemKey from the key that
	// NewKey makes.
	Next LogRef
	// Ref is the item key reference of Next. NewKey makes its item key in the
	// write transaction, so the key record commits with the version row.
	Ref    secret.ItemRef
	NewKey NewItemKeyFunc
	// Chunks holds one row for each chunk of Next, in order. Each row is
	// confirmed and names the blob key of its winning attempt.
	Chunks []ChunkRow
}

// RedactionStore is the transactional side of the job store for the artifacts
// of a redaction: the write of a new log version and the redaction of one
// item. Each method runs in one fenced transaction. An error changes nothing.
//
// The reads are on RecordStore. A SQL adapter implements this port in its own
// SQL and runs the conformance suite historytest or jobtest.RunRedactionStore.
type RedactionStore interface {
	// PutLogVersion stores p.Next as the current version of the step that holds
	// p.From, and moves p.From to the earlier versions of the step. The store
	// records p.Next and its chunk rows, and makes its item key in the same
	// transaction. It returns the stored version.
	//
	// A retry: when the current version of the step already replaces p.From,
	// the call writes nothing and returns that current version with a nil
	// error. The earlier redaction of p.From then ran its first step and failed
	// before its second step, so the caller redacts p.From only.
	//
	// It returns:
	//   - namespace.ErrFenced when p.Fence is stale, and nothing is written,
	//   - ErrNotFound for an unknown job, a job of another namespace, or p.From
	//     that is not a version of the job,
	//   - ErrInvalid when p.Next.Replaces is not p.From, or p.Next has no ID
	//     with the prefix of a log version,
	//   - ErrConflict when p.From is neither the current version of the step
	//     nor the version that the current version replaces,
	//   - history.ErrInProgress when p.From is open,
	//   - history.ErrRedacted when p.From is redacted,
	//   - secret.ErrShredded when the item key that NewKey makes is shredded.
	PutLogVersion(ctx context.Context, p LogVersionPut) (LogRef, error)
	// RedactItem redacts one log version of the job model, with the contract of
	// history.Redactor.Redact: it checks the rule of CheckLogRedaction in the
	// transaction, marks the version redacted with r.ID, shreds its item key,
	// appends r with a pending shred row for history.LiveTarget and for each
	// name in targets, and writes the audit entry e. The current version is the
	// version that no later version of its step replaces. The store finds the
	// version by its ID in the namespace, since r.Item names no job. Plans are
	// not in this port yet.
	//
	// It returns the stored record, with AuditHash set, and:
	//   - namespace.ErrFenced when f is stale, and nothing is written,
	//   - history.ErrItemNotFound when no version of the namespace has the ID
	//     of r.Item,
	//   - history.ErrInProgress for a version that is open,
	//   - history.ErrLatest for the current version when r.Cause is
	//     history.CauseRequest,
	//   - history.ErrRedacted with the stored record for a version that is
	//     redacted already,
	//   - audit.ErrInvalidEntry for an audit entry that does not validate.
	RedactItem(
		ctx context.Context, r history.Redaction, targets []string, e audit.Entry, f namespace.Fence,
	) (history.Redaction, error)
}
