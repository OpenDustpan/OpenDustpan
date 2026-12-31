// Package historyshredsvc has the rules and the store port of the shred operation:
// the tries to delete the content of a redaction.
package historyshredsvc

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
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrDone reports a start of a try on a shred target that is done.
var ErrDone = errors.New("the shred target is done")

// ErrSuperseded reports the result of a try that is not the current one:
// another try started after it, or the target was requeued. The result says
// nothing about the blobs that are there now.
var ErrSuperseded = errors.New("another try or a requeue came after this try of the shred target")

// ErrNotDue reports a try on a target before its next try is due: another
// try runs, or the pause after a failure did not end.
var ErrNotDue = errors.New("the next try of the shred target is not due")

// TryID is the random ID of one try, with the prefix "sht-". It is random
// and not a number, because a restore brings back an old number.
type TryID string

// newTryID returns a new random ID.
func newTryID() TryID {
	return TryID(ident.NewID("sht-"))
}

// Reason says why a target is still pending after a try. The empty reason
// is a target with no failed try.
type Reason string

// The reasons of a pending target, in the order of precedence: when more than
// one applies to a try, the first one is stored. For each reason up to
// StillUsed, a person must act.
const (
	// InvalidRecord is a record that names a blob that is not of its item.
	InvalidRecord Reason = "invalid-record"
	// NoKeys is a record that names no blob.
	NoKeys Reason = "no-keys"
	// NoErase is a blob store that cannot confirm a delete.
	NoErase Reason = "no-erase"
	// DeleteRefused is an object that is still there after the delete, or a
	// store that forbids the delete.
	DeleteRefused Reason = "delete-refused"
	// OldVersions is a bucket that keeps an old version or a delete marker.
	OldVersions Reason = "old-versions-remain"
	// StillUsed is a blob that a row of another item names.
	StillUsed Reason = "still-used"
	// NotAllowed is a principal with no grant on the namespace.
	NotAllowed Reason = "not-allowed"
	// Unreachable is a store that does not answer.
	Unreachable Reason = "unreachable"
	// BackupRunning is a backup that runs.
	BackupRunning Reason = "backup-running"
	// RestoreRunning is a restore that runs.
	RestoreRunning Reason = "restore-running"
	// TimeLimit is a try that used all its time while the store answered.
	TimeLimit Reason = "time-limit"
	// UploadWindow is a try that erased each blob while a late upload of a
	// plan can still come.
	UploadWindow Reason = "upload-window"
)

// The pauses between two tries.
const (
	// FirstPause is the pause after the first failure in a row, and after
	// each wait.
	FirstPause = 5 * time.Minute
	// MaxPause is the longest pause.
	MaxPause = 24 * time.Hour
)

// Reasons returns each reason, in the order of precedence.
func Reasons() []Reason {
	return []Reason{
		InvalidRecord, NoKeys, NoErase, DeleteRefused, OldVersions, StillUsed,
		NotAllowed, Unreachable, BackupRunning, RestoreRunning, TimeLimit,
		UploadWindow,
	}
}

// Valid reports whether r is one of Reasons.
func (r Reason) Valid() bool {
	return slices.Contains(Reasons(), r)
}

// Refused reports whether a person must act before the delete can end. The
// server still tries again.
func (r Reason) Refused() bool {
	return r.Valid() && slices.Index(Reasons(), r) <= slices.Index(Reasons(), StillUsed)
}

// waits reports whether r is the wait for a backup or a restore.
func (r Reason) waits() bool {
	return r == BackupRunning || r == RestoreRunning
}

// Lease is the shortest time from the start of a try to the next one. It is
// longer than the longest try, so no other try starts while one runs. When a
// server stops during a try, the target waits for this time, or for the pause
// after its failures when that is longer.
const Lease = 20 * time.Minute

// Pause returns the pause after the failures-th failure in a row:
// FirstPause for the first one, two times that for each more, and
// MaxPause at most.
func Pause(failures int) time.Duration {
	pause := FirstPause

	for range failures - 1 {
		pause *= 2
		if pause >= MaxPause {
			return MaxPause
		}
	}

	return pause
}

// Start is the start of one try on one target.
type Start struct {
	At     time.Time
	ID     history.RedactionID
	Target string
	// KeyBlobs holds the blobs of the wrapped item key that the try found. The
	// store adds each one to the record before the try erases it, because a
	// delete marker can hide it from the next try.
	KeyBlobs []blob.Key
	// TryID is empty for a new try. A try that runs gives its own ID when it
	// found one more key blob: then the start renews it.
	TryID TryID
}

// Validate returns history.ErrInvalidRedaction for a start with no time or with a key
// that is not valid.
func (s Start) Validate() error {
	if s.At.IsZero() {
		return fmt.Errorf("%w: a try needs a time", history.ErrInvalidRedaction)
	}

	for _, key := range s.KeyBlobs {
		if _, err := blob.ParseKey(key.String()); err != nil {
			return fmt.Errorf("%w: %w", history.ErrInvalidRedaction, err)
		}
	}

	return nil
}

// Try holds the stored values of the transaction that started a try. The
// try uses these values and not the ones that it read before, because a requeue
// can come between the two.
type Try struct {
	// Number is the number of the try on this target, from 1.
	Number int
	// ID names the try. The result of the try must give it back.
	ID TryID
	// Erased is the number of content keys that earlier tries erased with no
	// gap, from the first one. A restored row can hold a wrong number. The try
	// starts at 0 when it is larger than the number of the keys.
	Erased int
}

// Finish is one try that ended one target of one redaction.
type Finish struct {
	At     time.Time
	ID     history.RedactionID
	Target string
	// TryID is the ID of the Try.
	TryID TryID
}

// Validate returns history.ErrInvalidRedaction for a finish with no time or no try.
func (f Finish) Validate() error {
	if f.At.IsZero() {
		return fmt.Errorf("%w: a shred needs a time", history.ErrInvalidRedaction)
	}

	if f.TryID == "" {
		return fmt.Errorf("%w: the end of a shred needs its try", history.ErrInvalidRedaction)
	}

	return nil
}

// Failure is one try of the shred operation that did not end one target of
// one redaction.
type Failure struct {
	At time.Time
	// NextTry is the end of the window for UploadWindow. It is zero for
	// each other reason.
	NextTry time.Time
	ID      history.RedactionID
	Target  string
	Reason  Reason
	// TryID is the ID of the Try, or empty when Started is false.
	TryID TryID
	// Erased is the number of content keys that are gone with no gap, from the
	// first one. A smaller number than the stored one changes nothing.
	Erased int
	// Started is false for a try that ended before Log.StartShred.
	Started bool
}

// Validate returns history.ErrInvalidRedaction for a failure that no try can give.
func (f Failure) Validate() error {
	switch {
	case f.At.IsZero():
		return fmt.Errorf("%w: a shred failure needs a time", history.ErrInvalidRedaction)
	case !f.Reason.Valid():
		return fmt.Errorf("%w: a shred failure has no known reason", history.ErrInvalidRedaction)
	case f.Erased < 0:
		return fmt.Errorf("%w: a shred failure has a negative count", history.ErrInvalidRedaction)
	case f.Started == (f.TryID == ""), !f.Started && f.Erased != 0:
		return fmt.Errorf("%w: only a try that started has an ID and erased blobs", history.ErrInvalidRedaction)
	case f.Reason == UploadWindow && (!f.NextTry.After(f.At) || f.NextTry.After(f.At.Add(MaxPause))),
		f.Reason != UploadWindow && !f.NextTry.IsZero():
		return fmt.Errorf("%w: only the upload window gives the time of the next try", history.ErrInvalidRedaction)
	default:
		return nil
	}
}

// PendingTarget returns the shred target called name with no try yet. Its
// next try is due at the time due; a zero time means due at once, as after a
// requeue.
func PendingTarget(name string, due time.Time) history.ShredTarget {
	return history.ShredTarget{
		DoneAt: time.Time{}, LastTryAt: time.Time{}, NextTryAt: due, Target: name, State: history.ShredPending,
		LastError: "", Reason: "", Attempts: 0, Failures: 0, Erased: 0, TryID: "",
	}
}

// StartTry returns t with a try at the time at. An empty ID starts a new try, and
// the ID of the current try renews it with the same number. The next try is
// stored as if this one fails, and Lease later at least. So a server that
// stops during the try leaves a target that is tried again. It returns
// ErrDone for a target that is done, ErrNotDue for a new try before the
// time of the next one, and ErrSuperseded for the ID of another try.
func StartTry(t history.ShredTarget, at time.Time, current TryID) (history.ShredTarget, Try, error) {
	if t.State == history.ShredDone {
		return t, Try{}, ErrDone
	}

	if current != "" && current != TryID(t.TryID) {
		return t, Try{}, ErrSuperseded
	}

	if current == "" && t.NextTryAt.After(at) {
		return t, Try{}, ErrNotDue
	}

	if current == "" {
		t.Attempts = oneMore(t.Attempts)
		t.LastTryAt = at
		t.TryID = string(newTryID())
	}

	t.NextTryAt = at.Add(max(Pause(oneMore(t.Failures)), Lease))

	return t, Try{Number: t.Attempts, ID: TryID(t.TryID), Erased: t.Erased}, nil
}

// oneMore returns n + 1, and n at the largest count. A restored row can hold any
// number, and a count that overflows would stop each later try.
func oneMore(n int) int {
	return min(n, math.MaxInt32-1) + 1
}

// FinishTry returns t done at the time at, for the current try. The boolean is
// false when t was done already: then nothing changes. It returns
// ErrSuperseded for another try, because a later one can know a key blob
// that this one did not erase.
func FinishTry(t history.ShredTarget, try TryID, at time.Time) (history.ShredTarget, bool, error) {
	if t.State == history.ShredDone {
		return t, false, nil
	}

	// Defense in depth: Finish.Validate and the stores refuse an empty ID too. This
	// check stays so that no caller can end a target that has no try.
	if try == "" || try != TryID(t.TryID) {
		return t, false, ErrSuperseded
	}

	t.State = history.ShredDone
	t.DoneAt = at
	t.NextTryAt = time.Time{}
	t.Reason = ""
	t.Failures = 0
	t.TryID = ""

	return t, true, nil
}

// FailTry returns t after the failure f. The caller checked f with Validate. The
// boolean reports whether the store writes the audit entry: not for a target
// that is done, and not for a try that did not start with the stored reason.
// It returns ErrSuperseded for a try that started and is not the current one,
// and ErrNotDue for one that did not start before the time of the next try.
func FailTry(t history.ShredTarget, f Failure) (history.ShredTarget, bool, error) {
	if t.State == history.ShredDone {
		return t, false, nil
	}

	// Defense in depth: Failure.Validate refuses an empty ID too. This check stays so
	// that no caller can store the result of a try on a target that has none.
	if f.Started && (f.TryID == "" || f.TryID != TryID(t.TryID)) {
		return t, false, ErrSuperseded
	}

	if !f.Started && t.NextTryAt.After(f.At) {
		return t, false, ErrNotDue
	}

	waited := !f.Started && f.Reason.waits()
	audited := f.Started || Reason(t.Reason) != f.Reason

	if !f.Started && !waited {
		t.Attempts = oneMore(t.Attempts)
		t.LastTryAt = f.At
	}

	next := pauseAfter(t, f)
	next.Reason = string(f.Reason)
	next.Erased = max(t.Erased, f.Erased)

	if f.Started {
		next.TryID = ""
	}

	return next, audited, nil
}

// pauseAfter returns t with the count of failures and the time of the next try after
// the failure f. A wait keeps the count. A try that erased one more blob, or
// that only waits for the end of the upload window, starts it again.
func pauseAfter(t history.ShredTarget, f Failure) history.ShredTarget {
	switch {
	case f.Reason.waits():
		t.NextTryAt = f.At.Add(FirstPause)
	case f.Reason == UploadWindow:
		t.Failures = 0
		t.NextTryAt = f.NextTry
	case f.Reason == TimeLimit && f.Erased > t.Erased:
		t.Failures = 0
		t.NextTryAt = f.At.Add(FirstPause)
	default:
		t.Failures = oneMore(t.Failures)
		t.NextTryAt = f.At.Add(Pause(t.Failures))
	}

	return t
}

// Requeue returns t as a new pending target that is due at once, with its count
// of tries. The result of a try that started before is refused.
func Requeue(t history.ShredTarget) history.ShredTarget {
	out := PendingTarget(t.Target, time.Time{})
	out.Attempts = t.Attempts
	out.LastTryAt = t.LastTryAt

	return out
}

// Due names a redaction with a target whose next try is due.
type Due struct {
	ID        history.RedactionID
	Namespace namespace.Name
}

// Log stores the tries of the shred operation on the targets of the
// redaction records. The adapter that implements history.RedactionLog implements it
// too, on the same rows.
type Log interface {
	// DueShreds returns at most limit redactions of every namespace whose target
	// called target is pending with no next try after now. The oldest next try
	// comes first, then the order of the ID. The shred operation reads it. It
	// returns history.ErrInvalidRedaction for a limit that is not valid.
	DueShreds(ctx context.Context, target string, now time.Time, limit int) ([]Due, error)
	// StartShred starts or renews one try, with StartTry: it stores the
	// time of the next one, adds the key blobs to the record and appends the audit
	// entry e, in one transaction. The caller deletes nothing before it returned
	// nil. The time of e is the time of s. It returns the error of
	// Start.Validate, the errors of StartTry, history.ErrRedactionNotFound,
	// history.ErrTargetNotFound, audit.ErrInvalidEntry for an entry of another namespace,
	// and namespace.ErrFenced when the fence is stale.
	StartShred(ctx context.Context, s Start, e audit.Entry, fence namespace.Fence) (Try, error)
	// FinishShred marks the target done, with FinishTry, and appends the
	// audit entry e with the time of f, in one transaction. For a target that is
	// done, it keeps the first time, writes no entry and answers nil. It returns
	// the error of Finish.Validate, ErrSuperseded for a try that is not
	// the current one, history.ErrRedactionNotFound, history.ErrTargetNotFound,
	// audit.ErrInvalidEntry and namespace.ErrFenced.
	FinishShred(ctx context.Context, f Finish, e audit.Entry, fence namespace.Fence) error
	// NoteShredFailure stores the result f of a try that did not end the target,
	// with FailTry, and appends the audit entry e with the time of f, in
	// one transaction. It writes no entry for a wait that keeps the stored reason.
	// A call on a done target changes nothing, writes no entry and answers nil. It
	// returns the errors of Failure.Validate and FailTry, and the
	// other errors of FinishShred.
	NoteShredFailure(ctx context.Context, f Failure, e audit.Entry, fence namespace.Fence) error
	// RequeueShreds sets each shred target named in names, of every record of the
	// namespace of the fence, to pending again, as Requeue does: also
	// a target that is pending, because the blobs that an earlier try erased can
	// be back. A target of another name, and every target of another namespace,
	// stays as it is. A restore calls it after the swap, one time for each
	// namespace with a fence of that namespace, with history.LiveTarget and the source
	// target only: those are the two places that a restore can bring a blob back
	// to. It returns history.ErrInvalidRedaction when a name is empty, and
	// namespace.ErrFenced when the fence is stale.
	RequeueShreds(ctx context.Context, names []string, fence namespace.Fence) error
}
