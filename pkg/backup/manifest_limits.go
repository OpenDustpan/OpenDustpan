package backup

import (
	"errors"
	"fmt"
)

// ErrListTooLong means that a list of a backup has more entries than its
// limit. The backup copied no blob. A *ListTooLongError matches it.
var ErrListTooLong = errors.New("a list of the backup is too long")

// ListTooLongError names the list that is too long and its limit. It has no
// number of entries, because the collector stops at the limit.
type ListTooLongError struct {
	List  string
	Limit int64
}

// Error returns the text for the operator, with the command that helps.
func (e *ListTooLongError) Error() string {
	return fmt.Sprintf("The installation has more than %d entries for the list %q of a backup. "+
		"The backup copied no blob. Delete and purge the stacks and workspaces that nobody needs, "+
		"then run opendustpan backup again.", e.Limit, e.List)
}

// Is reports whether target is ErrListTooLong.
func (e *ListTooLongError) Is(target error) bool { return target == ErrListTooLong }

// listName names a list of a backup that is in parts.
type listName string

// The lists of a backup that are in parts, with the names of the manifest.
const (
	listBlobs         listName = "blobs"
	listDamaged       listName = "damaged"
	listRegistryFiles listName = "registryFiles"
)

// dir returns the name of the directory of the parts of l, and false for a
// name that is not a list in parts.
func (l listName) dir() (string, bool) {
	switch l {
	case listBlobs:
		return "blobs", true
	case listDamaged:
		return "damaged", true
	case listRegistryFiles:
		return "registry-files", true
	default:
		return "", false
	}
}

// backupLimits holds the limits of the lists of a backup. The writer and the
// reader get the same value, so a test with a small limit covers both.
type backupLimits struct {
	// partEntries is the number of entries in each part but the last one.
	partEntries int
	// partBytes is the largest size of a part.
	partBytes int64
	// listEntries is the largest number of entries of a list in parts.
	listEntries int64
}

// maxBackupLimits returns the limits of the server. It is the only value
// outside the tests.
//
// A blob key has at most 512 bytes, so 10,000 blob entries have about 6.9 MB
// at most, which is below the limit of a part.
func maxBackupLimits() backupLimits {
	const (
		entries = 10_000
		size    = 8 << 20
		total   = 10_000_000
	)
	return backupLimits{partEntries: entries, partBytes: size, listEntries: total}
}

// checkCount returns a *ListTooLongError when list has more entries than the
// limit.
func (l backupLimits) checkCount(list listName, entries int64) error {
	if entries > l.listEntries {
		return &ListTooLongError{List: string(list), Limit: l.listEntries}
	}

	return nil
}

// maxParts returns the largest number of parts of a list.
func (l backupLimits) maxParts() int64 {
	size := int64(l.partEntries)

	return (l.listEntries + size - 1) / size
}
