package job

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// Sentinel errors of the recovery file records.
var (
	// ErrUnstoredNone reports that no recovery file exists for the attempt and
	// invocation.
	ErrUnstoredNone = errors.New("no recovery file")
	// ErrUnstoredConflict reports an upload with other bytes than the kept
	// receipt of the attempt and invocation.
	ErrUnstoredConflict = errors.New("another recovery file exists for the attempt and invocation")
	// ErrUnstoredClosed reports an upload after the finish, takeover, restore
	// fence or the stored deadline.
	ErrUnstoredClosed = errors.New("the recovery window of the attempt is closed")
	// ErrUnstoredTooLarge reports a recovery file over the state upload limit.
	ErrUnstoredTooLarge = errors.New("recovery file is too large")
	// ErrUnstoredNotReady reports a recovery file that may not be deleted yet:
	// it is not reconciled, its retention period has not ended, or an open
	// change hold protects it.
	ErrUnstoredNotReady = errors.New("the recovery file is not ready for deletion")
)

// The results of the recovery file of a changing step.
const (
	// UnstoredKept means that the server kept the file of the step.
	UnstoredKept = "kept"
	// UnstoredLost means that the launcher found a file and could not keep it.
	UnstoredLost = "lost"
)

// The reasons of a lost recovery file.
const (
	// UnstoredTooLarge means the file is above the limit of a state upload.
	UnstoredTooLarge = "too-large"
	// UnstoredNotReadable means the launcher could not read the file safely.
	UnstoredNotReadable = "not-readable"
	// UnstoredNotAccepted means the server did not accept the upload.
	UnstoredNotAccepted = "not-accepted"
)

// MaxUnstoredStateBytes bounds one recovery file. It is the default limit of
// one state upload (workspace.DefaultMaxStateBytes).
const MaxUnstoredStateBytes = 32 << 20

// UnstoredState is the fact that a launcher reports about the recovery file
// errored.tfstate of one changing step.
type UnstoredState struct {
	Step   string
	Result string
	Reason string
	Size   *int64
	SHA256 string
}

// Validate returns an error that wraps ErrInvalid for a report that no
// launcher makes.
func (u *UnstoredState) Validate() error {
	if u == nil {
		return nil
	}
	if !ValidStepName(u.Step) {
		return fmt.Errorf("%w: recovery file step %q", ErrInvalid, u.Step)
	}
	switch u.Result {
	case UnstoredKept:
		return u.validateKept()
	case UnstoredLost:
		return u.validateLost()
	default:
		return fmt.Errorf("%w: unknown recovery file result %q", ErrInvalid, u.Result)
	}
}

func (u *UnstoredState) validateKept() error {
	if u.Reason != "" || u.Size == nil || *u.Size < 0 || !isSHA256(u.SHA256) {
		return fmt.Errorf("%w: a kept recovery file needs a size, a SHA-256 and no reason", ErrInvalid)
	}

	return nil
}

func (u *UnstoredState) validateLost() error {
	switch u.Reason {
	case UnstoredTooLarge, UnstoredNotReadable, UnstoredNotAccepted:
	default:
		return fmt.Errorf("%w: unknown recovery file reason %q", ErrInvalid, u.Reason)
	}
	if u.Size != nil && *u.Size < 0 {
		return fmt.Errorf("%w: recovery file size %d", ErrInvalid, *u.Size)
	}
	if u.SHA256 != "" && !isSHA256(u.SHA256) {
		return fmt.Errorf("%w: recovery file SHA-256 is not a lowercase SHA-256", ErrInvalid)
	}

	return nil
}

// isSHA256 reports whether s is a lowercase hexadecimal SHA-256.
func isSHA256(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}

	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}

// ValidUnstoredSHA256 reports whether s has the form of a lowercase SHA-256.
func ValidUnstoredSHA256(s string) bool { return isSHA256(s) }

// UnstoredStateSteps returns the changing steps of the current phase of j that
// began under token, as their names. It is empty for a phase with no record.
func (j *Job) UnstoredStateSteps(token int64) []string {
	if j.Current < 0 || j.Current >= len(j.Phases) {
		return nil
	}

	var out []string

	for i := range j.Spec.Steps {
		s := &j.Spec.Steps[i]
		if !s.ChangesResources || s.Phase != j.Phases[j.Current].Kind {
			continue
		}

		for k := range j.Phases[j.Current].Steps {
			r := &j.Phases[j.Current].Steps[k]
			if r.Name == s.Name && r.Token == token && !r.FinishedAt.IsZero() {
				out = append(out, s.Name)

				break
			}
		}
	}

	return out
}

// HasUnstoredStep reports whether step is a changing step of the current phase
// of j that began under token.
func (j *Job) HasUnstoredStep(token int64, step string) bool {
	return slices.Contains(j.UnstoredStateSteps(token), step)
}

// UnstoredStateRetention is how long the server keeps the encrypted recovery
// file and its receipt. It follows the default retention of stored state
// items until a state retention policy exists.
const UnstoredStateRetention = 400 * 24 * time.Hour

// UnstoredExpiryWarning is how long before the end of the retention period
// the job document warns that a reconciled recovery file becomes eligible for
// deletion.
const UnstoredExpiryWarning = 30 * 24 * time.Hour

// UnstoredAttemptID returns the stable server-derived ID of one attempt of a
// phase: the job, phase, durable operation and claim token. It reveals no
// claim token.
func UnstoredAttemptID(jobID ID, phase int, operation string, token int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("attempt\x00%s\x00%d\x00%s\x00%d", jobID, phase, operation, token)))

	return "att-" + hex.EncodeToString(sum[:16])
}

// UnstoredInvocationID returns the stable server-derived ID of one step
// invocation of an attempt.
func UnstoredInvocationID(attemptID, step string) string {
	sum := sha256.Sum256([]byte("invocation\x00" + attemptID + "\x00" + step))

	return "inv-" + hex.EncodeToString(sum[:16])
}

// UnstoredReceipt is one stored record of a recovery file or its loss.
type UnstoredReceipt struct {
	NamespaceID     namespace.ID
	Job             ID
	Attempt         string
	Invocation      string
	WorkspaceID     string
	SessionID       string
	Step            string
	ClaimID         string
	Timing          string
	Result          string
	Reason          string
	ItemKey         secret.ItemKeyID
	BlobKey         string
	StoredMD5       string
	StoredSize      int64
	SHA256          string
	Size            *int64
	ReceivedAt      time.Time
	StoredAt        time.Time
	ExpiresAt       time.Time
	Reconciled      time.Time
	StoredVersionID string
	StoredBy        string
}

// UnstoredTiming is the timing of the first accepted receipt.
const (
	UnstoredTimely = "timely"
	UnstoredLate   = "late"
)

// UnstoredStateInput is what a store records for one recovery file or loss.
type UnstoredStateInput struct {
	PC         PhaseClaim
	SessionID  string
	Step       string
	Result     string
	Reason     string
	Size       *int64
	SHA256     string
	ItemKey    secret.PreparedItemKey
	BlobKey    string
	StoredSize int64
	StoredMD5  string
}

// UnstoredStates is the persistence port of the recovery files of jobs.
type UnstoredStates interface {
	// PutUnstoredState records a kept file or a loss for the exact attempt,
	// invocation and step of the claim. It returns the existing receipt and
	// created=false for an identical retry inside the window. It returns
	// ErrUnstoredClosed after a finish, takeover, restore fence or deadline,
	// ErrUnstoredConflict for other bytes or result, and ErrInvalid for a step
	// that did not begin or does not change resources.
	PutUnstoredState(ctx context.Context, in UnstoredStateInput) (UnstoredReceipt, bool, error)
	// UnstoredState returns the receipt of the namespace, job, attempt and
	// invocation, or ErrUnstoredNone.
	UnstoredState(ctx context.Context, ns namespace.Name, job ID, attempt, invocation string) (UnstoredReceipt, error)
	// JobUnstoredStates returns the receipts of one job, newest first.
	JobUnstoredStates(ctx context.Context, ns namespace.Name, job ID) ([]UnstoredReceipt, error)
}

// UnstoredExpired is one recovery file whose retention period ended and whose
// deletion the sweep may try. Fence is the namespace fence that the list read.
type UnstoredExpired struct {
	Namespace namespace.Name
	Fence     namespace.Fence
	Receipt   UnstoredReceipt
}

// UnstoredRetention lists and deletes the recovery files whose retention period
// ended. The sweep reads the list after reconciliation, and the delete checks
// the same conditions again in its transaction.
type UnstoredRetention interface {
	// ListExpiredUnstoredStates returns at most limit recovery files whose
	// retention period ended at now or before, that are reconciled and that
	// no open change hold protects. The order is the end of the retention
	// period, then namespace, job, attempt and invocation.
	ListExpiredUnstoredStates(ctx context.Context, now time.Time, limit int) ([]UnstoredExpired, error)
	// PurgeExpiredUnstoredState deletes one expired, reconciled recovery file
	// and marks its item key shredded, in one transaction with the fence. An
	// open change hold, an unreconciled receipt or a retention period that
	// has not ended gives ErrUnstoredNotReady and changes nothing.
	PurgeExpiredUnstoredState(ctx context.Context, fence namespace.Fence, item UnstoredExpired) (UnstoredReceipt, error)
}

// UnstoredSizeText returns the size of a receipt for an audit reason.
func UnstoredSizeText(size *int64) string {
	if size == nil {
		return ""
	}

	return strconv.FormatInt(*size, 10)
}
