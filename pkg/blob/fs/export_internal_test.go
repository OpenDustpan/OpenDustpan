package fs

import "io/fs"

// SetAfterMakeDir makes s call f in each Put after the directory of the key
// is made and before it is opened.
func SetAfterMakeDir(s *Store, f func()) { s.hooks.afterMakeDir = f }

// SetAfterOpenDir makes s call f in each Put after the directory of the key
// is opened and before the link.
func SetAfterOpenDir(s *Store, f func()) { s.hooks.afterOpenDir = f }

// SetAfterLink makes s call f in each Put after the link of the key lands and
// before the directory of the key is synced.
func SetAfterLink(s *Store, f func()) { s.hooks.afterLink = f }

// SetSyncedDir makes s call f with each directory that a Put syncs.
func SetSyncedDir(s *Store, f func(fs.FileInfo)) { s.hooks.syncedDir = f }

// PruneWaits reports whether the prune of a Delete of s must wait now, because
// a Put holds the directory steps of its key.
func PruneWaits(s *Store) bool {
	if s.prune.TryLock() {
		s.prune.Unlock()

		return false
	}

	return true
}

// The steps of a ListPage that SetListStep reports.
const (
	StepOpen = stepOpen
	StepRead = stepRead
)

// SetListStep makes s call f in each ListPage before it opens a directory
// and before it reads the open directory.
func SetListStep(s *Store, f func(step, name string)) { s.hooks.listStep = f }
