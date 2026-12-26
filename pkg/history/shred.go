package history

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrShredDone reports a start of a try on a shred target that is done.
var ErrShredDone = errors.New("the shred target is done")

// ErrShredSuperseded reports the result of a try that is not the current one:
// another try started after it, or the target was requeued. The result says
// nothing about the blobs that are there now.
var ErrShredSuperseded = errors.New("another try or a requeue came after this try of the shred target")

// ErrShredNotDue reports a try on a target before its next try is due: another
// try runs, or the pause after a failure did not end.
var ErrShredNotDue = errors.New("the next try of the shred target is not due")

// ShredTryID is the random ID of one try, with the prefix "sht-". It is random
// and not a number, because a restore brings back an old number.
type ShredTryID string

// newShredTryID returns a new random ID.
func newShredTryID() ShredTryID {
	return ShredTryID(ident.NewID("sht-"))
}

// ShredReason says why a target is still pending after a try. The empty reason
// is a target with no failed try.
type ShredReason string

// The reasons of a pending target, in the order of precedence: when more than
// one applies to a try, the first one is stored. For each reason up to
// ShredStillUsed, a person must act.
const (
	// ShredInvalidRecord is a record that names a blob that is not of its item.
	ShredInvalidRecord ShredReason = "invalid-record"
	// ShredNoKeys is a record that names no blob.
	ShredNoKeys ShredReason = "no-keys"
	// ShredNoErase is a blob store that cannot confirm a delete.
	ShredNoErase ShredReason = "no-erase"
	// ShredDeleteRefused is an object that is still there after the delete, or a
	// store that forbids the delete.
	ShredDeleteRefused ShredReason = "delete-refused"
	// ShredOldVersions is a bucket that keeps an old version or a delete marker.
	ShredOldVersions ShredReason = "old-versions-remain"
	// ShredStillUsed is a blob that a row of another item names.
	ShredStillUsed ShredReason = "still-used"
	// ShredNotAllowed is a principal with no grant on the namespace.
	ShredNotAllowed ShredReason = "not-allowed"
	// ShredUnreachable is a store that does not answer.
	ShredUnreachable ShredReason = "unreachable"
	// ShredBackupRunning is a backup that runs.
	ShredBackupRunning ShredReason = "backup-running"
	// ShredRestoreRunning is a restore that runs.
	ShredRestoreRunning ShredReason = "restore-running"
	// ShredTimeLimit is a try that used all its time while the store answered.
	ShredTimeLimit ShredReason = "time-limit"
	// ShredUploadWindow is a try that erased each blob while a late upload of a
	// plan can still come.
	ShredUploadWindow ShredReason = "upload-window"
)

// The pauses between two tries.
const (
	// ShredFirstPause is the pause after the first failure in a row, and after
	// each wait.
	ShredFirstPause = 5 * time.Minute
	// ShredMaxPause is the longest pause.
	ShredMaxPause = 24 * time.Hour
)

// ShredReasons returns each reason, in the order of precedence.
func ShredReasons() []ShredReason {
	return []ShredReason{
		ShredInvalidRecord, ShredNoKeys, ShredNoErase, ShredDeleteRefused, ShredOldVersions, ShredStillUsed,
		ShredNotAllowed, ShredUnreachable, ShredBackupRunning, ShredRestoreRunning, ShredTimeLimit,
		ShredUploadWindow,
	}
}

// Valid reports whether r is one of ShredReasons.
func (r ShredReason) Valid() bool {
	return slices.Contains(ShredReasons(), r)
}

// Refused reports whether a person must act before the delete can end. The
// server still tries again.
func (r ShredReason) Refused() bool {
	return r.Valid() && slices.Index(ShredReasons(), r) <= slices.Index(ShredReasons(), ShredStillUsed)
}

// waits reports whether r is the wait for a backup or a restore.
func (r ShredReason) waits() bool {
	return r == ShredBackupRunning || r == ShredRestoreRunning
}

// ShredLease is the shortest time from the start of a try to the next one. It is
// longer than the longest try, so no other try starts while one runs. When a
// server stops during a try, the target waits for this time, or for the pause
// after its failures when that is longer.
const ShredLease = 20 * time.Minute

// ShredPause returns the pause after the failures-th failure in a row:
// ShredFirstPause for the first one, two times that for each more, and
// ShredMaxPause at most.
func ShredPause(failures int) time.Duration {
	pause := ShredFirstPause

	for range failures - 1 {
		pause *= 2
		if pause >= ShredMaxPause {
			return ShredMaxPause
		}
	}

	return pause
}

// ShredStart is the start of one try on one target.
type ShredStart struct {
	At     time.Time
	ID     RedactionID
	Target string
	// KeyBlobs holds the blobs of the wrapped item key that the try found. The
	// store adds each one to the record before the try erases it, because a
	// delete marker can hide it from the next try.
	KeyBlobs []blob.Key
	// TryID is empty for a new try. A try that runs gives its own ID when it
	// found one more key blob: then the start renews it.
	TryID ShredTryID
}

// Validate returns ErrInvalidRedaction for a start with no time or with a key
// that is not valid.
func (s ShredStart) Validate() error {
	if s.At.IsZero() {
		return fmt.Errorf("%w: a try needs a time", ErrInvalidRedaction)
	}

	for _, key := range s.KeyBlobs {
		if _, err := blob.ParseKey(key.String()); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidRedaction, err)
		}
	}

	return nil
}

// ShredTry holds the stored values of the transaction that started a try. The
// try uses these values and not the ones that it read before, because a requeue
// can come between the two.
type ShredTry struct {
	// Number is the number of the try on this target, from 1.
	Number int
	// ID names the try. The result of the try must give it back.
	ID ShredTryID
	// Erased is the number of content keys that earlier tries erased with no
	// gap, from the first one. A restored row can hold a wrong number. The try
	// starts at 0 when it is larger than the number of the keys.
	Erased int
}

// ShredFinish is one try that ended one target of one redaction.
type ShredFinish struct {
	At     time.Time
	ID     RedactionID
	Target string
	// TryID is the ID of the ShredTry.
	TryID ShredTryID
}

// Validate returns ErrInvalidRedaction for a finish with no time or no try.
func (f ShredFinish) Validate() error {
	if f.At.IsZero() {
		return fmt.Errorf("%w: a shred needs a time", ErrInvalidRedaction)
	}

	if f.TryID == "" {
		return fmt.Errorf("%w: the end of a shred needs its try", ErrInvalidRedaction)
	}

	return nil
}

// ShredFailure is one try of the shred operation that did not end one target of
// one redaction.
type ShredFailure struct {
	At time.Time
	// NextTry is the end of the window for ShredUploadWindow. It is zero for
	// each other reason.
	NextTry time.Time
	ID      RedactionID
	Target  string
	Reason  ShredReason
	// TryID is the ID of the ShredTry, or empty when Started is false.
	TryID ShredTryID
	// Erased is the number of content keys that are gone with no gap, from the
	// first one. A smaller number than the stored one changes nothing.
	Erased int
	// Started is false for a try that ended before ShredLog.StartShred.
	Started bool
}

// Validate returns ErrInvalidRedaction for a failure that no try can give.
func (f ShredFailure) Validate() error {
	switch {
	case f.At.IsZero():
		return fmt.Errorf("%w: a shred failure needs a time", ErrInvalidRedaction)
	case !f.Reason.Valid():
		return fmt.Errorf("%w: a shred failure has no known reason", ErrInvalidRedaction)
	case f.Erased < 0:
		return fmt.Errorf("%w: a shred failure has a negative count", ErrInvalidRedaction)
	case f.Started == (f.TryID == ""), !f.Started && f.Erased != 0:
		return fmt.Errorf("%w: only a try that started has an ID and erased blobs", ErrInvalidRedaction)
	case f.Reason == ShredUploadWindow && (!f.NextTry.After(f.At) || f.NextTry.After(f.At.Add(ShredMaxPause))),
		f.Reason != ShredUploadWindow && !f.NextTry.IsZero():
		return fmt.Errorf("%w: only the upload window gives the time of the next try", ErrInvalidRedaction)
	default:
		return nil
	}
}

// PendingShredTarget returns the shred target called name with no try yet. Its
// next try is due at the time due.
func PendingShredTarget(name string, due time.Time) ShredTarget {
	return ShredTarget{
		DoneAt: time.Time{}, LastTryAt: time.Time{}, NextTryAt: due, Target: name, State: ShredPending,
		LastError: "", Reason: "", Attempts: 0, Failures: 0, Erased: 0, TryID: "",
	}
}

// Start returns t with a try at the time at. An empty ID starts a new try, and
// the ID of the current try renews it with the same number. The next try is
// stored as if this one fails, and ShredLease later at least. So a server that
// stops during the try leaves a target that is tried again. It returns
// ErrShredDone for a target that is done, ErrShredNotDue for a new try before the
// time of the next one, and ErrShredSuperseded for the ID of another try.
func (t ShredTarget) Start(at time.Time, current ShredTryID) (ShredTarget, ShredTry, error) {
	if t.State == ShredDone {
		return t, ShredTry{}, ErrShredDone
	}

	if current != "" && current != t.TryID {
		return t, ShredTry{}, ErrShredSuperseded
	}

	if current == "" && t.NextTryAt.After(at) {
		return t, ShredTry{}, ErrShredNotDue
	}

	if current == "" {
		t.Attempts = oneMore(t.Attempts)
		t.LastTryAt = at
		t.TryID = newShredTryID()
	}

	t.NextTryAt = at.Add(max(ShredPause(oneMore(t.Failures)), ShredLease))

	return t, ShredTry{Number: t.Attempts, ID: t.TryID, Erased: t.Erased}, nil
}

// oneMore returns n + 1, and n at the largest count. A restored row can hold any
// number, and a count that overflows would stop each later try.
func oneMore(n int) int {
	return min(n, math.MaxInt32-1) + 1
}

// Finish returns t done at the time at, for the current try. The boolean is
// false when t was done already: then nothing changes. It returns
// ErrShredSuperseded for another try, because a later one can know a key blob
// that this one did not erase.
func (t ShredTarget) Finish(try ShredTryID, at time.Time) (ShredTarget, bool, error) {
	if t.State == ShredDone {
		return t, false, nil
	}

	if try == "" || try != t.TryID {
		return t, false, ErrShredSuperseded
	}

	t.State = ShredDone
	t.DoneAt = at
	t.NextTryAt = time.Time{}
	t.Reason = ""
	t.Failures = 0
	t.TryID = ""

	return t, true, nil
}

// Fail returns t after the failure f. The caller checked f with Validate. The
// boolean reports whether the store writes the audit entry: not for a target
// that is done, and not for a wait that keeps its reason. It returns
// ErrShredSuperseded for a try that started and is not the current one, and
// ErrShredNotDue for one that did not start before the time of the next try.
func (t ShredTarget) Fail(f ShredFailure) (ShredTarget, bool, error) {
	if t.State == ShredDone {
		return t, false, nil
	}

	if f.Started && f.TryID != t.TryID {
		return t, false, ErrShredSuperseded
	}

	if !f.Started && t.NextTryAt.After(f.At) {
		return t, false, ErrShredNotDue
	}

	waited := !f.Started && f.Reason.waits()
	audited := !waited || t.Reason != f.Reason

	if !f.Started && !waited {
		t.Attempts = oneMore(t.Attempts)
		t.LastTryAt = f.At
	}

	next := t.pause(f)
	next.Reason = f.Reason
	next.Erased = max(t.Erased, f.Erased)

	if f.Started {
		next.TryID = ""
	}

	return next, audited, nil
}

// pause returns t with the count of failures and the time of the next try after
// the failure f. A wait keeps the count. A try that erased one more blob, or
// that only waits for the end of the upload window, starts it again.
func (t ShredTarget) pause(f ShredFailure) ShredTarget {
	switch {
	case f.Reason.waits():
		t.NextTryAt = f.At.Add(ShredFirstPause)
	case f.Reason == ShredUploadWindow:
		t.Failures = 0
		t.NextTryAt = f.NextTry
	case f.Reason == ShredTimeLimit && f.Erased > t.Erased:
		t.Failures = 0
		t.NextTryAt = f.At.Add(ShredFirstPause)
	default:
		t.Failures = oneMore(t.Failures)
		t.NextTryAt = f.At.Add(ShredPause(t.Failures))
	}

	return t
}

// Requeue returns t as a new pending target that is due at once, with its count
// of tries. The result of a try that started before is refused.
func (t ShredTarget) Requeue() ShredTarget {
	out := PendingShredTarget(t.Target, time.Time{})
	out.Attempts = t.Attempts
	out.LastTryAt = t.LastTryAt

	return out
}

// DueShred names a redaction with a target whose next try is due.
type DueShred struct {
	ID        RedactionID
	Namespace namespace.Name
}

// ShredLog stores the tries of the shred operation on the targets of the
// redaction records. The adapter that implements RedactionLog implements it
// too, on the same rows.
type ShredLog interface {
	// DueShreds returns at most limit redactions of every namespace whose target
	// called target is pending with no next try after now. The oldest next try
	// comes first, then the order of the ID. The shred operation reads it. It
	// returns ErrInvalidRedaction for a limit that is not valid.
	DueShreds(ctx context.Context, target string, now time.Time, limit int) ([]DueShred, error)
	// StartShred starts or renews one try, with ShredTarget.Start: it stores the
	// time of the next one, adds the key blobs to the record and appends the audit
	// entry e, in one transaction. The caller deletes nothing before it returned
	// nil. The time of e is the time of s. It returns the error of
	// ShredStart.Validate, the errors of ShredTarget.Start, ErrRedactionNotFound,
	// ErrTargetNotFound, audit.ErrInvalidEntry for an entry of another namespace,
	// and namespace.ErrFenced when the fence is stale.
	StartShred(ctx context.Context, s ShredStart, e audit.Entry, fence namespace.Fence) (ShredTry, error)
	// FinishShred marks the target done, with ShredTarget.Finish, and appends the
	// audit entry e with the time of f, in one transaction. For a target that is
	// done, it keeps the first time, writes no entry and answers nil. It returns
	// the error of ShredFinish.Validate, ErrShredSuperseded for a try that is not
	// the current one, ErrRedactionNotFound, ErrTargetNotFound,
	// audit.ErrInvalidEntry and namespace.ErrFenced.
	FinishShred(ctx context.Context, f ShredFinish, e audit.Entry, fence namespace.Fence) error
	// NoteShredFailure stores the result f of a try that did not end the target,
	// with ShredTarget.Fail, and appends the audit entry e with the time of f, in
	// one transaction. It writes no entry for a wait that keeps the stored reason.
	// A call on a done target changes nothing, writes no entry and answers nil. It
	// returns the errors of ShredFailure.Validate and ShredTarget.Fail, and the
	// other errors of FinishShred.
	NoteShredFailure(ctx context.Context, f ShredFailure, e audit.Entry, fence namespace.Fence) error
	// RequeueShreds sets each shred target named in names, of every record of the
	// namespace of the fence, to pending again, as ShredTarget.Requeue does: also
	// a target that is pending, because the blobs that an earlier try erased can
	// be back. A target of another name, and every target of another namespace,
	// stays as it is. A restore calls it after the swap, one time for each
	// namespace with a fence of that namespace, with LiveTarget and the source
	// target only: those are the two places that a restore can bring a blob back
	// to. It returns ErrInvalidRedaction when a name is empty, and
	// namespace.ErrFenced when the fence is stale.
	RequeueShreds(ctx context.Context, names []string, fence namespace.Fence) error
}
