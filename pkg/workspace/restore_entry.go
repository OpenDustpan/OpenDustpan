package workspace

import (
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
)

// The keys of the changes that the audit entry of a restore holds.
const (
	// RestoreChangeFrom is the key of the change that names the state version
	// that the restore copied.
	RestoreChangeFrom = "restored-from"
	// RestoreChangeVersion is the key of the change that names the new state
	// version that the restore made current.
	RestoreChangeVersion = "state-version"
)

// checkRestoreTemplate returns audit.ErrInvalidEntry when the template e of the
// audit entry of a restore of w is not an entry of the kind change with the
// outcome success in the namespace of w, or names another unit ID than w. The
// check runs before the restore writes anything, so a bad entry writes no
// version and no blob. It refuses a template, it never changes one.
//
// Defense in depth: the store checks the entry and its namespace again in the
// transaction of the finalize. This check stays so that a new caller of the
// service cannot start a restore whose entry the store will refuse, and it
// does not rely on the store.
func checkRestoreTemplate(e audit.Entry, w Workspace, now time.Time) error {
	if e.Namespace != w.Ref.Namespace {
		return fmt.Errorf("%w: the entry of a restore names namespace %q, the workspace is in %q",
			audit.ErrInvalidEntry, e.Namespace, w.Ref.Namespace)
	}

	if e.ObjectID != "" && e.ObjectID != w.ID.String() {
		return fmt.Errorf("%w: the entry of a restore names another unit", audit.ErrInvalidEntry)
	}

	if e.Kind != audit.KindChange || e.Outcome != audit.OutcomeSuccess {
		return fmt.Errorf("%w: the entry of a restore must be a change with the outcome success",
			audit.ErrInvalidEntry)
	}

	probe := e
	probe.At = now

	if err := probe.Validate(); err != nil {
		return fmt.Errorf("entry of a restore: %w", err)
	}

	return nil
}

// restoreEntry returns the audit entry of the restore of src into the new
// version sv of w, from the template e that the caller filled with the facts
// of the request. The entry holds the time of the finalize, the unit ID, the
// new version as its version, and one change for the version that the
// restore copied and one for the new version. The changes of e come first:
// the caller can add the decision record of the state.write gates there.
func restoreEntry(e audit.Entry, w Workspace, src, sv StateVersion) audit.Entry {
	out := e
	out.At = sv.FinalizedAt
	out.ObjectID = w.ID.String()
	out.Version = sv.ID.String()
	out.Changes = append(slices.Clone(e.Changes),
		audit.Change{Key: RestoreChangeFrom, Old: nil, New: src.ID.String(), Layer: "", TakesEffect: ""},
		audit.Change{Key: RestoreChangeVersion, Old: nil, New: sv.ID.String(), Layer: "", TakesEffect: ""},
	)

	return out
}

// CheckRestoreEntry returns audit.ErrInvalidEntry when e is not the audit
// entry of the restore that sv records: an entry of the kind change with the
// outcome success, with the ID of the workspace of sv as its unit ID, the ID
// of sv as its version, and the change restored-from with the version that sv
// restores. A store calls it before it writes the restore, so an entry that
// names another restore writes nothing.
//
// Defense in depth: the service builds the entry from a checked template, and
// the store validates the entry and its namespace. This check stays so that a
// new caller of the store cannot commit a restore with the entry of another
// write, and it does not rely on them.
func CheckRestoreEntry(sv StateVersion, e audit.Entry) error {
	if sv.RestoredFrom == "" {
		return fmt.Errorf("%w: the version of a restore names no source version", audit.ErrInvalidEntry)
	}

	if e.Kind != audit.KindChange || e.Outcome != audit.OutcomeSuccess {
		return fmt.Errorf("%w: the entry of a restore must be a change with the outcome success",
			audit.ErrInvalidEntry)
	}

	if e.ObjectID != sv.Workspace.String() || e.Version != sv.ID.String() {
		return fmt.Errorf("%w: the entry of a restore names another unit or version", audit.ErrInvalidEntry)
	}

	for _, c := range e.Changes {
		if c.Key == RestoreChangeFrom && c.New == sv.RestoredFrom.String() {
			return nil
		}
	}

	return fmt.Errorf("%w: the entry of a restore does not name the restored version", audit.ErrInvalidEntry)
}
