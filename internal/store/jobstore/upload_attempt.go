package jobstore

import (
	"context"
	"errors"
	"regexp"

	"opendustpan.org/opendustpan/internal/store/schema"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var (
	// ErrInvalidUpload refuses an inconsistent record without repeating the keys.
	ErrInvalidUpload = errors.New("invalid plan upload attempt")
	// ErrUploadTaken refuses reuse, including a retry after an uncertain commit.
	ErrUploadTaken = errors.New("plan upload attempt already reserved")
	// ErrUploadMissing covers both absent and out-of-scope attempts.
	ErrUploadMissing = errors.New("plan upload attempt not found")
	// ErrUploadStore reports a statement that failed for another reason than a
	// database that does not answer. It hides the text of the driver.
	ErrUploadStore = errors.New("cannot use the plan upload attempt store")

	uploadID = regexp.MustCompile("^upload-[a-z2-7]{20}$")
)

// UploadOwner identifies one plan item in its original workspace.
type UploadOwner struct {
	NamespaceID namespace.ID
	WorkspaceID workspace.ID
	AttemptID   string
}

// Valid checks the shape of the owner. The transaction checks live membership.
func (o UploadOwner) Valid() bool {
	_, err := namespace.ParseID(o.NamespaceID.String())
	return err == nil && o.WorkspaceID != "" && uploadID.MatchString(o.AttemptID)
}

// UploadAttempt records intended objects before staging. Its age alone gives
// no authority to reclaim either object.
type UploadAttempt struct {
	Owner       UploadOwner
	DisplayKey  blob.Key
	ApplyKey    blob.Key
	CreatedAtMs int64
}

// Valid binds both keys to the same scoped item on insert and on read.
func (a UploadAttempt) Valid() bool {
	prefix := "namespaces/" + a.Owner.NamespaceID.String() + "/upload/" + a.Owner.AttemptID + "/"
	return a.Owner.Valid() && a.CreatedAtMs > 0 &&
		a.DisplayKey.String() == prefix+string(job.OutputPlanDisplay) &&
		a.ApplyKey.String() == prefix+string(job.OutputPlanApply)
}

// faultError is a statement that failed for a reason that no caller can act
// on. Its text is fixed. It keeps the error of the driver for the log, as
// storeerr.Error does.
type faultError struct{ cause error }

func (e *faultError) Error() string { return ErrUploadStore.Error() }

func (e *faultError) Unwrap() []error { return []error{ErrUploadStore, e.cause} }

// UploadError returns an error whose text holds no driver text. It keeps each
// refusal that a caller must tell apart: the fence, the scope, maintenance mode,
// a binary below the minimum version, a canceled request and a database that
// does not answer. Each other error becomes ErrUploadStore, so that a fault of
// the store does not look like a database that is down.
func UploadError(err error) error {
	if err == nil {
		return nil
	}

	for _, known := range []error{
		namespace.ErrFenced, namespace.ErrNotFound, workspace.ErrNotFound,
		ErrInvalidUpload, ErrUploadMissing, ErrUploadTaken,
		maintenance.ErrInMaintenance, maintenance.ErrUnavailable,
	} {
		if errors.Is(err, known) {
			return known
		}
	}

	if minimum, ok := errors.AsType[*schema.MinimumError](err); ok {
		return minimum
	}

	// The text of this error is the class of the failure, never driver text.
	if unavailable, ok := errors.AsType[*storeerr.Error](err); ok {
		return unavailable
	}

	for _, known := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, known) {
			return known
		}
	}

	return &faultError{cause: err}
}
