package changehold

import (
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// CheckWorkspaceRelease verifies the forced release prepared by the workspace
// service against the locked read and adds the old lock to the release entry.
// CheckWorkspaceLock must first establish that an open hold owns this lock.
func CheckWorkspaceRelease(before, after *workspace.Workspace, at time.Time, entry *audit.Entry) error {
	lock := before.Lock
	if !lock.Locked() {
		if *after != *before {
			return workspace.ErrUploadDenied
		}

		return nil
	}

	if lock.ID == "" || lock.LockedAt.IsZero() || lock.JobID == "" || lock.SetByRestore() {
		return workspace.ErrUploadDenied
	}

	want := *before
	var cleared workspace.Lock
	want.Lock, want.UpdatedAt = cleared, at
	want.Revision++
	want.LastRelease = workspace.Release{
		At: at, LockID: lock.ID, Holder: lock.Holder, By: entry.Subject, Kind: workspace.ReleaseForced,
	}
	if *after != want {
		return workspace.ErrUploadDenied
	}

	lockedAt := lock.LockedAt.UTC().Format(time.RFC3339)
	entry.Changes = append(entry.Changes,
		audit.Change{Key: "lock-holder", Old: &lock.Holder, New: "", Layer: "", TakesEffect: ""},
		audit.Change{Key: "locked-at", Old: &lockedAt, New: "", Layer: "", TakesEffect: ""},
	)

	return nil
}
