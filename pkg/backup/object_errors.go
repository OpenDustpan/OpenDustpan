package backup

import (
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/blob"
)

// LiveBlobDiffersText ends the error text of a LiveBlobDiffersError.
const LiveBlobDiffersText = "the restore does not overwrite it"

// LiveBlobDiffersError reports a blob in the live store with other bytes than
// the backup names for its key. It matches ErrCorrupt, so that no retry runs,
// but its text does not say that the backup is corrupt.
type LiveBlobDiffersError struct {
	Key    string
	Backup ID
}

// Error returns the text with the quoted key, cut to 256 bytes.
func (e *LiveBlobDiffersError) Error() string {
	return fmt.Sprintf("live blob %q has other bytes than backup %s, and "+LiveBlobDiffersText,
		truncateKey(e.Key), e.Backup)
}

// Is reports whether target is ErrCorrupt.
func (e *LiveBlobDiffersError) Is(target error) bool {
	return target == ErrCorrupt
}

// objectDiffersError reports a blob in the backup target whose bytes are not
// the ones that the manifest names. It matches ErrCorrupt. The server log gets
// the detail, and the restore row gets only the key.
type objectDiffersError struct {
	detail error
	key    blob.Key
}

// Error implements error.
func (e *objectDiffersError) Error() string {
	return e.detail.Error()
}

// Unwrap returns the detail.
func (e *objectDiffersError) Unwrap() error {
	return e.detail
}

// Is reports whether target is ErrCorrupt.
func (e *objectDiffersError) Is(target error) bool {
	return target == ErrCorrupt
}

// manifestChangedError reports a manifest in the backup target that is not the
// one that the stage of the restore checked: it has other bytes, it cannot be
// read as a manifest, or it is gone. It matches ErrCorrupt and wraps the cause.
type manifestChangedError struct {
	cause  error
	backup ID
}

// Error implements error.
func (e *manifestChangedError) Error() string {
	return e.text() + ": " + e.cause.Error()
}

// Unwrap returns the cause.
func (e *manifestChangedError) Unwrap() error {
	return e.cause
}

// Is reports whether target is ErrCorrupt.
func (e *manifestChangedError) Is(target error) bool {
	return target == ErrCorrupt
}

// text returns the stable text, which holds nothing from the target.
func (e *manifestChangedError) text() string {
	return "the manifest of backup " + e.backup.String() + " changed during the restore: " + ErrCorrupt.Error()
}

// changedObjectText answers the stored text of a refusal at a manifest that
// changed, at a blob of the backup whose bytes differ, or at a live blob whose
// bytes differ. It reports whether err is one of them, and false for a key
// that is not a valid key.
//
// Defense in depth: the caller of each error parsed or checked the key. This
// check stays so that a new caller cannot put other text of the backup into the
// row that GET shows.
func changedObjectText(err error) (string, bool) {
	if changed, ok := errors.AsType[*manifestChangedError](err); ok && changed != nil {
		return changed.text(), true
	}

	if differs, ok := errors.AsType[*LiveBlobDiffersError](err); ok && differs != nil {
		if _, parseErr := blob.ParseKey(differs.Key); parseErr != nil {
			return "", false
		}

		return differs.Error(), true
	}

	if differs, ok := errors.AsType[*objectDiffersError](err); ok && differs != nil {
		if _, parseErr := blob.ParseKey(differs.key.String()); parseErr != nil {
			return "", false
		}

		return fmt.Sprintf("object %q of the backup has other bytes than the manifest names: %s",
			truncateKey(differs.key.String()), ErrCorrupt), true
	}

	return "", false
}
