// Package workspace models OpenTofu workspaces inside a namespace: their
// identity, their lock and their state versions (RFC 1). The namespace is the
// organization that OpenTofu's cloud block names.
//
// The server never reads state. With OpenTofu's state encryption it may be
// opaque, so lineage, serial and MD5 come from the client's request, and only
// the MD5 is checked, against the bytes uploaded.
package workspace

import (
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Sentinel errors returned by this package and by its ports.
var (
	// ErrNotFound reports that a workspace does not exist.
	ErrNotFound = errors.New("workspace not found")
	// ErrBlobsRemain reports that a blob of a purged unit may remain after a
	// delete (ADR 47). The blob purge record stays for the sweep.
	ErrBlobsRemain = errors.New("blobs of the purged unit remain")
	// ErrAlreadyExists reports that a workspace with the same name exists in the namespace.
	ErrAlreadyExists = errors.New("workspace already exists")
	// ErrInvalidName reports a workspace name that fails validation.
	ErrInvalidName = errors.New("invalid workspace name")
	// ErrLocked reports a lock request on a workspace that is already locked.
	ErrLocked = errors.New("workspace is locked")
	// ErrPendingState reports a delete of a workspace that has a pending state
	// version: an upload that started and did not finish or expire.
	ErrPendingState = errors.New("workspace has a pending state version")
	// ErrNotLocked reports an operation that needs the caller to hold the lock.
	ErrNotLocked = errors.New("workspace is not locked")
	// ErrOverrideRefused reports an override that the unit or its namespace
	// does not allow, or that the caller lacks the action for. Its text names
	// the switch and the action that would allow it (ADR 44, decision 8).
	ErrOverrideRefused = errors.New("write refused")
	// ErrNoRecorder reports a write that uses an override and gives no callback
	// that records it. The write is refused before it changes anything, so that
	// no override goes without an audit entry.
	ErrNoRecorder = errors.New("override needs a record callback")
	// ErrLockedByOther reports a lock held by someone other than the caller.
	ErrLockedByOther = errors.New("workspace is locked by someone else")
	// ErrLockTokenMismatch reports a lock that the caller's subject holds but
	// another token or job took. It wraps ErrLockedByOther, so a caller that
	// tests for that error sees it too. A force-unlock releases such a lock.
	ErrLockTokenMismatch = fmt.Errorf("%w: the lock was taken with another token or job", ErrLockedByOther)
	// ErrJobWrite reports a state write with the job token of a job that may
	// not write the state of the workspace: its phase did not pass
	// change.apply, it holds another unit, or it ended. It wraps
	// identity.ErrJobTokenWrite.
	ErrJobWrite = fmt.Errorf("%w: the job may not write the state of this workspace", identity.ErrJobTokenWrite)
	// ErrJobLock reports a lock request with the job token of a job that may
	// not take the lock of the workspace: it is canceling, it holds another
	// unit, or it ended. It wraps identity.ErrJobTokenWrite.
	ErrJobLock = fmt.Errorf("%w: the job may not lock this workspace", identity.ErrJobTokenWrite)
	// ErrLockMismatch reports a write that names a lock ID other than the current lock.
	ErrLockMismatch = errors.New("lock ID does not match the current lock")
	// ErrConcurrentModification reports that the workspace changed between read and write.
	ErrConcurrentModification = errors.New("workspace changed concurrently")
	// ErrInvalidLockID reports a lock ID that the caller chose and that fails validation.
	ErrInvalidLockID = errors.New("invalid lock ID")
	// ErrMissingDependency reports a Config without a required port.
	ErrMissingDependency = errors.New("missing dependency")
	// ErrMissingSealer reports a Config without a Sealer. Every service
	// seals state, so none runs without one.
	ErrMissingSealer = errors.New("missing sealer")
)

const maxNameLength = 90

// Name is a validated workspace name: 1 to 90 ASCII letters, digits, '-' and
// '_', the rule OpenTofu's cloud block and the TFE API share.
type Name string

// ParseName validates s as a workspace name. A refusal states the rule and
// echoes s as ident.Echo does. An empty s gets the same text as an invalid
// one.
func ParseName(s string) (Name, error) {
	if s == "" || len(s) > maxNameLength {
		return "", nameRuleError(s)
	}

	for _, c := range []byte(s) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return "", nameRuleError(s)
		}
	}

	return Name(s), nil
}

// nameRuleError returns the refusal of the workspace name s: ErrInvalidName,
// the echo of s and the rule of a workspace name.
func nameRuleError(s string) error {
	return fmt.Errorf(
		"%w: %s: use 1 to %d ASCII letters, digits, - and _", ErrInvalidName, ident.Echo(s), maxNameLength,
	)
}

// String returns the name as a plain string.
func (n Name) String() string {
	return string(n)
}

// Ref is the identity clients use: namespace (organization) and name.
type Ref struct {
	Namespace namespace.Name
	Name      Name
}

// String formats the reference as namespace/name.
func (r Ref) String() string {
	return r.Namespace.String() + "/" + r.Name.String()
}

// ID is a workspace's stable, opaque identifier ("ws-..."). API paths after
// the first lookup use it, so it must survive renames.
type ID string

// String returns the ID as a plain string.
func (id ID) String() string {
	return string(id)
}

// Lock is who holds a workspace and why. The zero Lock means unlocked.
type Lock struct {
	LockedAt time.Time
	// ID identifies this acquisition. The same principal locking again after a
	// force-unlock gets a new ID, so a state version declared before the
	// force-unlock cannot finalize afterwards. The TFE protocol sends no lock
	// ID, so with a shared token a stale job's later declare or unlock is
	// attributed to the new lock: CI jobs should use distinct principals.
	ID string
	// Holder is the subject of the principal holding the lock.
	Holder string
	Reason string
	// TokenID names the stored access token that took the lock, or is empty
	// when the lock has no token: a console session, a job token or a
	// bootstrap token, and each lock that the HTTP backend takes. The TFE
	// protocol sends no lock ID, so the TFE declare compares this field with
	// the token of the caller. Another token of the same subject then does not
	// pass as the holder, and the gates and the access limit of that token run.
	TokenID string
	// JobID names the job whose job token took the lock, or is empty when no
	// job token took it. The TFE declare compares it with the job of the
	// caller, so another job of the same subject does not pass as the holder.
	JobID string
}

// RestoreLockHolder is the holder of a lock that a restore sets. No principal
// has this subject: the principal service refuses each subject with this
// prefix, and no credential resolves to one.
const RestoreLockHolder = "housekeeping:restore"

// NewRestoreLock returns the lock that a restore sets at the time at on the
// workspace of the job jobID, which gave no result. restore is the ID of the
// restore, or empty for a restore with no record. The lock has a new ID, so a
// client that names the lock of before the restore does not hold it.
//
// The lock stores no job: only its reason names jobID, for a person. So no rule
// about the job of a lock takes that job as the owner of this lock.
//
// Only a force-unlock ends the lock. No unlock and no state write passes under
// it, also not one of the job itself (see SetByRestore).
func NewRestoreLock(at time.Time, restore, jobID string) Lock {
	return NewRestoreLockOf(RestoreLockNoResult, at, restore, jobID)
}

// RestoreLockOf returns the lock that a restore sets with the cause cause, at
// the time at, on the workspace of the job jobID.
func (s *Service) RestoreLockOf(cause RestoreLockCause, at time.Time, restore, jobID string) Lock {
	return NewRestoreLockOf(cause, at, restore, jobID)
}

// RestoreLockCause tells why a restore locks a workspace.
type RestoreLockCause int

const (
	// RestoreLockNoResult is the cause of a lock when the change of the job had
	// begun in the backup.
	RestoreLockNoResult RestoreLockCause = iota
	// RestoreLockLiveChange is the cause of a lock when the job had begun its
	// change on the live server, in the data that the restore replaced.
	RestoreLockLiveChange
	// RestoreLockLiveUnknown is the cause of a lock when the server could not read
	// the live state of the job, so a change can have begun.
	RestoreLockLiveUnknown
)

// text returns the start of the reason of a lock.
func (c RestoreLockCause) text() string {
	if c == RestoreLockLiveChange {
		return "a job had begun a change on the live server when the restore replaced its data"
	}

	if c == RestoreLockLiveUnknown {
		return "the live state of a job could not be read when the restore replaced its data"
	}

	return "a job from before the restore gave no result"
}

// NewRestoreLockOf is NewRestoreLock with the cause of the lock in its reason.
func NewRestoreLockOf(cause RestoreLockCause, at time.Time, restore, jobID string) Lock {
	if restore == "" {
		restore = "with no record"
	}

	return Lock{
		LockedAt: at, ID: ident.NewID("lock-"), Holder: RestoreLockHolder,
		Reason:  fmt.Sprintf("%s: restore %s, job %s", cause.text(), restore, jobID),
		TokenID: "", JobID: "",
	}
}

// SetByRestore reports whether a restore set the lock. Nobody holds such a
// lock: each check of the holder refuses it.
//
// Defense in depth: no caller has the subject RestoreLockHolder. The checks
// that use SetByRestore stay so that a caller with that subject, or the job
// that the restore ended, still does not pass. They do not rely on the principal
// service or on the new ID of the lock.
func (l Lock) SetByRestore() bool {
	return l.Holder == RestoreLockHolder
}

// TakenBy reports whether a caller with tokenID and jobID took the lock. The
// caller matches by the stored token of the lock, or by its job. A lock with
// neither is taken only by a caller with neither. An empty ID never matches
// an ID that the lock holds, and fails closed. No caller took a lock that a
// restore set.
func (l Lock) TakenBy(tokenID, jobID string) bool {
	switch {
	case l.SetByRestore():
		return false
	case l.TokenID != "" && tokenID == l.TokenID:
		return true
	case l.JobID != "" && jobID == l.JobID:
		return true
	default:
		return l.TokenID == "" && l.JobID == "" && tokenID == "" && jobID == ""
	}
}

// Bound reports whether the lock stores the token or the job that took it. A
// state write under a bound lock passes only for that token or that job (see
// Workspace.refuseOtherBinding). A lock with no stored token and no job binds
// only its holder subject.
func (l Lock) Bound() bool {
	return l.TokenID != "" || l.JobID != "" || l.SetByRestore()
}

// Locked reports whether the lock is held.
func (l Lock) Locked() bool {
	return l.Holder != ""
}

// ReleaseKind is how the last lock of a workspace ended.
type ReleaseKind string

// The kinds of a release. The zero ReleaseKind means that the workspace keeps
// no record of a release.
const (
	// ReleaseNormal is a release by the holder of the lock.
	ReleaseNormal ReleaseKind = "normal"
	// ReleaseForced is a force-unlock. The releaser is the principal that
	// forced the release, and it is usually not the holder.
	ReleaseForced ReleaseKind = "forced"
)

// Valid reports whether k is ReleaseNormal or ReleaseForced. Any other value,
// the zero value included, is no record.
func (k ReleaseKind) Valid() bool {
	return k == ReleaseNormal || k == ReleaseForced
}

// ReleaseWindow is how long the record of a release matches a request that
// repeats the release. No tool lock has a lease to use as the bound: an
// OpenTofu lock has none. 24 hours is far above each retry window of the
// CLIs, which is seconds to minutes, and a record cannot match an unlock from
// a later day.
const ReleaseWindow = 24 * time.Hour

// Release is the record of the last released lock of a workspace. A write of
// OpenTofu can commit while its answer is lost, and OpenTofu then sends the
// request again. The record lets the repeat of an unlock or a force-unlock
// succeed without a change. The zero Release means no record.
type Release struct {
	// At is the time of the release.
	At time.Time
	// LockID is the ID of the released lock.
	LockID string
	// Holder is the subject of the principal that held the lock.
	Holder string
	// By is the subject of the principal that released the lock: the holder
	// in a normal release, the principal that forced it in a forced release.
	By string
	// Kind is how the lock ended.
	Kind ReleaseKind
}

// NoRelease returns the zero Release: no record of a release.
func NoRelease() Release {
	return Release{At: time.Time{}, LockID: "", Holder: "", By: "", Kind: ""}
}

// Recorded reports whether r is a record of a release. A record with a kind
// that is not valid is no record, so it matches no request.
func (r Release) Recorded() bool {
	return r.Kind.Valid()
}

// ReleaseRepeat is a request that can repeat the last release of a workspace.
type ReleaseRepeat struct {
	// LockID is the lock ID that the request names. It is empty when the
	// protocol sends none: then the record matches on the principals only.
	LockID string
	// Holder is the holder that the request names, or empty. Only a forced
	// release reads it: a force-unlock can name the lock that it saw.
	Holder string
	// Caller is the subject of the principal that sends the request.
	Caller string
	// Kind is the kind of release that the request asks for.
	Kind ReleaseKind
}

// Workspace is the aggregate root for one OpenTofu state.
type Workspace struct {
	CreatedAt time.Time
	UpdatedAt time.Time
	Lock      Lock
	// LastRelease is the record of the last released lock. It is the zero
	// Release when the workspace has no record, for example before its first
	// release.
	LastRelease Release
	ID          ID
	Ref         Ref
	// NamespaceID is the ID of the namespace in Ref. The store fills it in the
	// read that returns the workspace, so a state blob call needs no read of
	// the namespace. A write ignores it: the row keeps the namespace name.
	NamespaceID namespace.ID
	// InCollection is true when a collection holds the workspace. The store
	// fills it in the read that returns the workspace, so a write path that
	// needs a workspace in a collection adds no read of its own. A list and a
	// page leave it false. A write does not store it; the workspace that a
	// service write returns keeps the value of its read.
	InCollection bool
	// Overrides holds the switches of this unit. A switch only narrows the
	// switch of its namespace: an override needs both (ADR 44, decision 6).
	Overrides namespace.Overrides
	// Revision increases with every change; stores accept a write only if they
	// hold Revision-1.
	Revision int64
	// Origin names the job whose token made the request that writes the row.
	// A write records it when it releases the lock and publishes the current
	// version of the unit; a read gives it as zero.
	Origin identity.StateOrigin
}

// RepeatsRelease reports whether q repeats the release that the record of w
// names, at now. It is true only when all of these are true:
//   - w is not locked;
//   - the record is valid, of the kind of q, and less than ReleaseWindow old;
//   - q names no lock ID, or the lock ID of the record;
//   - for a normal release, the caller is the holder of the record;
//   - for a forced release, the caller is the releaser of the record, and q
//     names no holder or the holder of the record.
//
// A repeat changes nothing: the caller answers success without a write and
// without an audit entry.
func (w Workspace) RepeatsRelease(now time.Time, q ReleaseRepeat) bool {
	r := w.LastRelease

	switch {
	case w.Lock.Locked(), !r.Recorded(), r.Kind != q.Kind, q.Caller == "":
		return false
	case r.At.IsZero(), now.Sub(r.At) >= ReleaseWindow:
		return false
	case q.LockID != "" && q.LockID != r.LockID:
		return false
	case r.Kind == ReleaseNormal:
		return r.Holder == q.Caller
	default:
		return r.By == q.Caller && (q.Holder == "" || q.Holder == r.Holder)
	}
}

// RepeatsLock reports whether a lock request of holder under lockID repeats
// the lock that w holds: the lock is held, with the same lock ID, the same holder
// and the same job. jobID is empty for a request with no job. The client of the HTTP
// backend chose the ID, so a match is the same request. A repeat changes nothing.
//
// A job does not repeat the lock of the person who started it, or of another job of that
// person: it cannot write under that lock. A lock bound to an access token
// was not taken through the HTTP backend, so it cannot be a repeat. Nobody repeats the lock of a restore.
func (w Workspace) RepeatsLock(holder, jobID, lockID string) bool {
	return w.Lock.Locked() && !w.Lock.SetByRestore() && lockID != "" && w.Lock.ID == lockID &&
		w.Lock.Holder == holder &&
		w.Lock.JobID == jobID &&
		w.Lock.TokenID == ""
}

// lock takes the lock for holder under a new lock ID.
func (w Workspace) lock(now time.Time, holder, reason string) (Workspace, error) {
	return w.lockAs(now, holder, reason, ident.NewID("lock-"))
}

// lockBound is lock that records tokenID and jobID, the stored access token
// and the job that take the lock. Each is empty when the caller has none.
func (w Workspace) lockBound(now time.Time, holder, reason, tokenID, jobID string) (Workspace, error) {
	next, err := w.lock(now, holder, reason)
	if err != nil {
		return Workspace{}, err
	}

	next.Lock.TokenID = tokenID
	next.Lock.JobID = jobID

	return next, nil
}

// lockAs takes the lock for holder under lockID. The HTTP backend names its
// lock in its LOCK request, and it sends that ID back with each write (ADR 49,
// decision 6), so the lock keeps the ID the client chose.
func (w Workspace) lockAs(now time.Time, holder, reason, lockID string) (Workspace, error) {
	if w.Lock.Locked() {
		return Workspace{}, lockRefused(w.Lock, fmt.Errorf(
			"%w by %s since %s",
			ErrLocked,
			w.Lock.Holder,
			w.Lock.LockedAt.Format(time.RFC3339),
		))
	}

	return w.withLock(now, Lock{LockedAt: now, ID: lockID, Holder: holder, Reason: reason, TokenID: "", JobID: ""}), nil
}

// unlock releases holder's lock, and records a normal release.
func (w Workspace) unlock(now time.Time, holder string) (Workspace, error) {
	if err := w.heldBy(holder); err != nil {
		return Workspace{}, err
	}

	return w.released(now, holder, ReleaseNormal), nil
}

// unlockBound is unlock for a caller that names its token and its job. The
// lock is released only when the caller took it: the same stored token, or the
// same job. A lock with no token and no job is released only by a caller with
// no token and no job. An empty ID names no one caller, so it never matches a
// lock that holds an ID. Any other caller of the same subject gets
// ErrLockTokenMismatch and the lock stays (see Lock.TakenBy).
func (w Workspace) unlockBound(now time.Time, holder, tokenID, jobID string) (Workspace, error) {
	if err := w.heldBy(holder); err != nil {
		return Workspace{}, err
	}

	if !w.Lock.TakenBy(tokenID, jobID) {
		return Workspace{}, lockRefused(w.Lock, fmt.Errorf("%w: held by %s", ErrLockTokenMismatch, w.Lock.Holder))
	}

	return w.released(now, holder, ReleaseNormal), nil
}

// refuseOtherBinding refuses a state write of the holder subject under a
// bound lock of that subject, when the caller is not the stored token or the
// job that took the lock: ErrLockTokenMismatch, which matches
// ErrLockedByOther. tokenID and jobID name the caller. Each is empty when the
// caller has none, and an empty ID never matches an ID that the lock holds,
// so a caller that names no token fails closed. A job writes only under the lock
// that it took, so for a job a lock that is not bound is refused too: it is the
// lock of the person who started the job. A free workspace, a lock of another
// subject and, for a caller with no job, a lock that is not bound give nil: the
// subject check of the write applies to them.
func (w Workspace) refuseOtherBinding(holder, tokenID, jobID string) error {
	if !w.Lock.Locked() || w.Lock.Holder != holder || (!w.Lock.Bound() && jobID == "") {
		return nil
	}

	if w.Lock.TakenBy(tokenID, jobID) {
		return nil
	}

	return lockRefused(w.Lock, fmt.Errorf("%w: held by %s", ErrLockTokenMismatch, w.Lock.Holder))
}

// forceUnlock releases the lock whoever holds it, and records a forced
// release by the principal by.
func (w Workspace) forceUnlock(now time.Time, by string) (Workspace, error) {
	if !w.Lock.Locked() {
		return Workspace{}, ErrNotLocked
	}

	return w.released(now, by, ReleaseForced), nil
}

// released returns a copy of w without its lock, one revision on, with the
// record of the release of the lock of w by the principal by.
func (w Workspace) released(now time.Time, by string, kind ReleaseKind) Workspace {
	next := w.withLock(now, Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: ""})
	next.LastRelease = Release{At: now, LockID: w.Lock.ID, Holder: w.Lock.Holder, By: by, Kind: kind}

	return next
}

// heldBy reports whether holder holds the lock. Nobody holds a lock that a
// restore set.
func (w Workspace) heldBy(holder string) error {
	switch {
	case !w.Lock.Locked():
		return ErrNotLocked
	case w.Lock.SetByRestore():
		return lockRefused(w.Lock, fmt.Errorf("%w: held by %s until a force-unlock", ErrLockedByOther, w.Lock.Holder))
	case w.Lock.Holder != holder:
		return lockRefused(w.Lock, fmt.Errorf("%w: held by %s", ErrLockedByOther, w.Lock.Holder))
	default:
		return nil
	}
}

// withLock returns a copy of w holding lock, one revision on.
// bump records a change of the unit at now.
func (w Workspace) bump(now time.Time) Workspace {
	next := w
	next.UpdatedAt = now
	next.Revision++

	return next
}

func (w Workspace) withLock(now time.Time, lock Lock) Workspace {
	next := w
	next.Lock = lock
	next.UpdatedAt = now
	next.Revision++

	return next
}

// LockRefusedError is the refusal of a call because of the current lock of
// the workspace: a lock of a locked workspace, an unlock by another holder,
// or a write with another lock ID or with none. It names the lock as the
// refusing revision held it, so a caller can show the holder without a
// second read that could see another lock. It matches the sentinel of the
// refusal: ErrLocked, ErrLockedByOther or ErrLockMismatch.
type LockRefusedError struct {
	// Lock is the lock of the workspace when the call was refused. It is the
	// zero Lock when a write named a lock ID on an unlocked workspace.
	Lock Lock
	// Err is the refusal. It wraps the sentinel, and it is never nil.
	Err error
}

// Error returns the text of the refusal.
func (e *LockRefusedError) Error() string { return e.Err.Error() }

// Unwrap returns the refusal, which wraps its sentinel.
func (e *LockRefusedError) Unwrap() error { return e.Err }

// lockRefused returns err as a LockRefusedError that names lock.
func lockRefused(lock Lock, err error) error {
	return &LockRefusedError{Lock: lock, Err: err}
}

// RefusingLock returns the lock of the first LockRefusedError in the chain
// of err, and false when the chain holds none, for example for a refusal of
// the store after a lost compare-and-swap.
func RefusingLock(err error) (Lock, bool) {
	if refused, ok := errors.AsType[*LockRefusedError](err); ok {
		return refused.Lock, true
	}

	return Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: ""}, false
}
