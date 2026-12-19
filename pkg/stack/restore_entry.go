package stack

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The keys of the changes that the audit entry of a restore holds.
const (
	// RestoreChangeFrom is the key of the change that names the stack version
	// that the restore copied.
	RestoreChangeFrom = "restored-from"
	// RestoreChangeVersion is the key of the change that names the new stack
	// version that the restore wrote.
	RestoreChangeVersion = "state-version"
	// RestoreChangeUpdate is the key of the change that names the update of
	// kind restore.
	RestoreChangeUpdate = "update"
)

// checkRestoreTemplate returns audit.ErrInvalidEntry when the template e of the
// audit entry of a restore of the stack with the ID stackID in the namespace
// ns is not an entry of the kind change with the outcome success in ns, or
// names another unit ID than stackID. The check runs before the
// restore makes an update, so a bad entry writes nothing. It refuses a
// template, it never changes one.
//
// Defense in depth: the store checks the entry, its namespace and its restore
// again in the transaction of the end of the update. This check stays so that
// a new caller of the service cannot start a restore whose entry the store
// will refuse, and it does not rely on the store.
func checkRestoreTemplate(e audit.Entry, ns namespace.Name, stackID ID, now time.Time) error {
	if e.Namespace != ns {
		return fmt.Errorf("%w: the entry of a restore names namespace %q, the stack is in %q",
			audit.ErrInvalidEntry, e.Namespace, ns)
	}

	if e.ObjectID != "" && e.ObjectID != stackID.String() {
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

// restoreEntry returns the audit entry of the ended restore u of the stack with
// the ID stackID,
// from the template e that the caller filled with the facts of the request.
// The entry holds the end time of u, the stack ID, the new version as its
// version, and one change each for the version that the restore copied, the
// new version and the update. The changes of e come first: the caller can add
// the decision record of the state.write gates there.
func restoreEntry(e audit.Entry, stackID ID, u Update) audit.Entry {
	version := strconv.FormatInt(u.Version, 10)

	out := e
	out.At = u.EndedAt
	out.ObjectID = stackID.String()
	out.Version = version
	out.Changes = append(slices.Clone(e.Changes),
		audit.Change{
			Key: RestoreChangeFrom, Old: nil, New: strconv.FormatInt(u.RestoredFrom, 10), Layer: "", TakesEffect: "",
		},
		audit.Change{Key: RestoreChangeVersion, Old: nil, New: version, Layer: "", TakesEffect: ""},
		audit.Change{Key: RestoreChangeUpdate, Old: nil, New: u.ID.String(), Layer: "", TakesEffect: ""},
	)

	return out
}

// CheckRestoreEntry returns audit.ErrInvalidEntry when e is not the audit
// entry of the succeeded restore u of the stack with the ID stackID: an entry
// of the kind change with the outcome success, with stackID as its unit ID,
// the version of u as its version, and the change restored-from with the
// version that u restores. A store calls it in the transaction of the end of
// u, with the stack ID that the transaction resolved, before it writes.
//
// Defense in depth: the service builds the entry from a checked template, and
// the store validates the entry and its namespace. This check stays so that a
// new caller of the store cannot end an update with the entry of another
// write, and it does not rely on them.
func CheckRestoreEntry(u Update, stackID ID, e audit.Entry) error {
	if u.Kind != KindRestore || u.RestoredFrom <= 0 || u.Status != StatusSucceeded || u.Version <= 0 {
		return fmt.Errorf("%w: the entry of a restore needs a succeeded update of kind restore",
			audit.ErrInvalidEntry)
	}

	if e.Kind != audit.KindChange || e.Outcome != audit.OutcomeSuccess {
		return fmt.Errorf("%w: the entry of a restore must be a change with the outcome success",
			audit.ErrInvalidEntry)
	}

	if e.ObjectID != stackID.String() || e.Version != strconv.FormatInt(u.Version, 10) {
		return fmt.Errorf("%w: the entry of a restore names another stack or version", audit.ErrInvalidEntry)
	}

	from := strconv.FormatInt(u.RestoredFrom, 10)

	for _, c := range e.Changes {
		if c.Key == RestoreChangeFrom && c.New == from {
			return nil
		}
	}

	return fmt.Errorf("%w: the entry of a restore does not name the restored version", audit.ErrInvalidEntry)
}
