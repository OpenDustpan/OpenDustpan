package history

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// MaxReasonLength is the longest redaction reason, in characters.
const MaxReasonLength = 1000

// RetentionReason is the reason of a redaction at the end of a retention
// period.
const RetentionReason = "retention period ended"

// RedactionID is the stable, opaque ID of one redaction, with the prefix
// "rdx-".
type RedactionID string

// redactionPrefix starts every redaction ID.
const redactionPrefix = "rdx-"

// NewRedactionID returns a new random redaction ID.
func NewRedactionID() RedactionID {
	return RedactionID(ident.NewID(redactionPrefix))
}

// Cause says why a redaction exists.
type Cause string

// The causes of a redaction.
const (
	// CauseRequest is a redaction that a principal asked for.
	CauseRequest Cause = "request"
	// CauseRetention is the end of the retention period of an item. Its
	// actor is the principal of the purpose history-retention (the Expirer
	// sets it) and its reason is RetentionReason.
	CauseRetention Cause = "retention"
	// CauseRestore is a redaction that a restore found in the ledger of a
	// backup target. It has no reason, because the ledger holds none.
	CauseRestore Cause = "restore"
	// CausePurge is the cause of a Tombstone: the final delete of a unit.
	// A Redaction never has it.
	CausePurge Cause = "purge"
)

// Valid reports whether c is one of the causes of a Redaction. CausePurge
// is the cause of a Tombstone only, so it is not valid here.
func (c Cause) Valid() bool {
	return c == CauseRequest || c == CauseRetention || c == CauseRestore
}

// LiveTarget is the shred target of the live blob store. Every redaction
// has it, as its first target.
const LiveTarget = "@live"

// ShredState is the state of one shred target of a redaction.
type ShredState string

// The states of a shred target.
const (
	// ShredPending is a target where the key blob or a content blob may
	// still exist.
	ShredPending ShredState = "pending"
	// ShredDone is a target that holds the ledger object of the redaction
	// and no longer holds the key blob or a content blob of the item.
	ShredDone ShredState = "done"
)

// ShredTarget is one place where a redaction deletes the key blob and the
// content blobs of its item: LiveTarget, or a backup target as the backups
// table names it, for example "dir:/backups" or "s3://bucket/prefix".
// Its methods hold the rules of a try. A store of redactions reads the row,
// calls one method and stores the result, in one transaction.
type ShredTarget struct {
	DoneAt    time.Time
	LastTryAt time.Time
	// NextTryAt is the earliest time of the next try. The first one is the time
	// of the redaction, so new targets do not go before the ones that wait. It
	// is zero for a target that is requeued or done.
	NextTryAt time.Time
	Target    string
	State     ShredState
	// LastError is text for an operator, for a target of a Tombstone only. It
	// never holds a credential or driver text.
	LastError string
	// Reason says why the last try did not end the target of a Redaction.
	Reason   ShredReason
	Attempts int
	// Failures is the number of failures in a row. The pause to the next try
	// comes from it.
	Failures int
	// Erased is the number of content keys, in the order of the record, that
	// are gone with no gap from the first one. The next try starts after them.
	Erased int
	// TryID names the try that can end the target. It is empty when no try runs.
	TryID ShredTryID
}

// Redaction is the record of one redaction. It keeps who redacted which
// item, when and why, the item key that it shredded, the content blobs that
// it deletes, and the state of each shred target. AuditHash is the hash of
// the audit entry that the redaction wrote: the Redactor sets it on the
// stored record, and a restore copies it from the ledger. A record never
// holds content.
type Redaction struct {
	At        time.Time
	Item      ItemRef
	ID        RedactionID
	By        Actor
	Reason    string
	Cause     Cause
	ItemKey   secret.ItemKeyID
	AuditHash string
	Blobs     []blob.Key
	// KeyBlobs holds the known blobs of the wrapped item key.
	KeyBlobs []blob.Key
	Targets  []ShredTarget
}

// Pending reports whether a target of r is still pending.
func (r Redaction) Pending() bool {
	for i := range r.Targets {
		if r.Targets[i].State != ShredDone {
			return true
		}
	}

	return false
}

// Validate reports whether r is a record that a store can append. It
// returns ErrInvalidReason for a bad reason and ErrInvalidRedaction or
// ErrInvalidItem for other fields. It does not check the targets: the
// store makes one pending row for each target name.
func (r Redaction) Validate() error {
	if err := r.Item.Validate(); err != nil {
		return err
	}

	if !strings.HasPrefix(string(r.ID), redactionPrefix) || !ident.Valid(string(r.ID), maxIDLength) {
		return fmt.Errorf("%w: ID %q", ErrInvalidRedaction, r.ID)
	}

	if !r.Cause.Valid() {
		return fmt.Errorf("%w: cause %q", ErrInvalidRedaction, r.Cause)
	}

	if r.By.Subject == "" || r.At.IsZero() {
		return fmt.Errorf("%w: actor and time are required", ErrInvalidRedaction)
	}

	if _, err := secret.ParseItemKeyID(string(r.ItemKey)); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidRedaction, err)
	}

	if r.Cause == CauseRestore && r.Reason == "" {
		return nil
	}

	return ValidateReason(r.Reason)
}

// ValidateReason reports whether reason is 1 to MaxReasonLength characters
// of plain text with no control characters. It returns ErrInvalidReason
// otherwise.
func ValidateReason(reason string) error {
	if strings.TrimSpace(reason) == "" {
		return fmt.Errorf("%w: a reason is required", ErrInvalidReason)
	}

	if !utf8.ValidString(reason) {
		return fmt.Errorf("%w: the reason is not UTF-8", ErrInvalidReason)
	}

	if utf8.RuneCountInString(reason) > MaxReasonLength {
		return fmt.Errorf("%w: the reason is longer than %d characters", ErrInvalidReason, MaxReasonLength)
	}

	if ident.HasHidden(reason) {
		return fmt.Errorf("%w: the reason holds a control, format or separator character", ErrInvalidReason)
	}

	return nil
}

// RedactionCursor is the position after which a page of redactions starts:
// the order key of the last record of the page before.
type RedactionCursor struct {
	At time.Time
	ID RedactionID
}

// RedactionLog is the persistence port of redaction records. A record is
// append-only: only the state of its shred targets changes.
type RedactionLog interface {
	// AppendRedaction stores r with one pending shred row for LiveTarget
	// and one for each name in targets, in this order, and returns the
	// stored record. A redaction writes it in the transaction that marks
	// the item. It returns ErrRedacted with the stored record when the item
	// already has a redaction, the error of Redaction.Validate for an
	// invalid record, and namespace.ErrFenced when the fence is stale.
	AppendRedaction(ctx context.Context, r Redaction, targets []string, fence namespace.Fence) (Redaction, error)
	// GetRedaction returns the record id of the namespace ns, or
	// ErrRedactionNotFound.
	GetRedaction(ctx context.Context, ns namespace.Name, id RedactionID) (Redaction, error)
	// RedactionOf returns the record of item, or ErrRedactionNotFound when
	// the item has none.
	RedactionOf(ctx context.Context, item ItemRef) (Redaction, error)
	// ListRedactions returns at most limit records of unit, newest first by
	// time, then by ID. With a cursor, it returns only the records after the
	// cursor in that order.
	ListRedactions(ctx context.Context, unit Unit, after *RedactionCursor, limit int) ([]Redaction, error)
}

// Redactor redacts one kind of history item. Each tool implements it for its
// own state items with its own tables, and the job model implements it for
// plans and job logs, so shared code redacts an item by its reference only.
type Redactor interface {
	// Redact checks the item of r and, in one fenced transaction, marks the
	// item redacted with r.ID, marks its item key shredded, appends r to the
	// redaction log with a pending shred row for LiveTarget and for each
	// name in targets, and writes the audit entry e. The tool stamps the
	// time of e. A failed audit write makes the redaction fail and changes
	// nothing. It returns the stored record with AuditHash set to the hash
	// of the stored audit entry, and:
	//   - ErrItemNotFound when the item does not exist,
	//   - ErrLatest for the latest state item of the unit, which includes
	//     the replay base of an update that has not ended or whose journal
	//     is not replayed yet, with every cause. ErrLatest also for the
	//     current version of a job log when r.Cause is CauseRequest. With
	//     CauseRetention, the current version of a job log is redacted like
	//     any other version: retention may expire it, a person may not,
	//   - ErrInProgress for an item that is not finished, and for any item
	//     of a stack while an update on that stack is active,
	//   - ErrBlamePending for a state item before blame compared it and the
	//     next state item,
	//   - ErrRedacted with the earlier record for an item that is redacted,
	//   - namespace.ErrFenced when the fence is stale.
	Redact(ctx context.Context, r Redaction, targets []string, e audit.Entry, fence namespace.Fence) (Redaction, error)
}

// LedgerObject returns the blob key of the ledger object of the redaction
// id in a backup target: redactions/<id>.json. The shred operation writes it
// one time in each target before it deletes a blob there. It returns an error
// that wraps blob.ErrInvalidKey when the key is not a valid blob key.
func LedgerObject(id RedactionID) (blob.Key, error) {
	// Defense in depth: a redaction ID comes from NewRedactionID or from the
	// store; this check stays so that an ID that skipped those layers cannot
	// build a key that the blob store refuses or that leaves redactions/.
	key, err := blob.ParseKey("redactions/" + string(id) + ".json")
	if err != nil {
		return "", fmt.Errorf("ledger object of a redaction: %w", err)
	}

	return key, nil
}

// LedgerRecord is the content of a ledger object. Restore and the backup
// check read it, so they treat a blob that it names as redacted, not
// missing. It holds the hash of the audit entry of the redaction, never the
// reason or a name.
type LedgerRecord struct {
	ID        RedactionID      `json:"id"`
	Cause     Cause            `json:"cause"`
	Namespace namespace.Name   `json:"namespace"`
	Tool      string           `json:"tool"`
	UnitID    string           `json:"unitID"`
	Kind      secret.ItemKind  `json:"kind"`
	Item      string           `json:"item"`
	ItemKey   secret.ItemKeyID `json:"itemKey"`
	AuditHash string           `json:"auditHash"`
	Blobs     []blob.Key       `json:"blobs"`
	AtMs      int64            `json:"atMs"`
}

// Ledger returns the ledger record of r.
func (r Redaction) Ledger() LedgerRecord {
	return LedgerRecord{
		ID:        r.ID,
		Cause:     r.Cause,
		Namespace: r.Item.Unit.Namespace,
		Tool:      r.Item.Unit.Tool,
		UnitID:    r.Item.Unit.ID,
		Kind:      r.Item.Kind,
		Item:      r.Item.Item,
		ItemKey:   r.ItemKey,
		AuditHash: r.AuditHash,
		Blobs:     r.Blobs,
		AtMs:      r.At.UnixMilli(),
	}
}
