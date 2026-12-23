package jobstore

import (
	"errors"
	"regexp"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/job"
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

// UploadError keeps transaction and driver details out of reconciliation results.
func UploadError(err error) error {
	if err == nil {
		return nil
	}
	for _, known := range []error{
		namespace.ErrFenced, namespace.ErrNotFound, workspace.ErrNotFound,
		ErrInvalidUpload, ErrUploadMissing, ErrUploadTaken,
	} {
		if errors.Is(err, known) {
			return known
		}
	}
	return namespace.ErrUnavailable
}
