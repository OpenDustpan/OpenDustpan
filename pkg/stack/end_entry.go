package stack

import (
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/audit"
)

// EndChangeUpdate is the key of the change that names the update in the audit
// entry of the end of an update that did not start.
const EndChangeUpdate = "update"

// unstartedEntry returns the audit entry of the end of the update u of the
// stack with the ID stackID, which did not start, from the template e that the
// caller filled with the facts of the request. The entry holds the end time of
// u, the stack ID and one change that names the update.
func unstartedEntry(e audit.Entry, stackID ID, u Update) audit.Entry {
	out := e
	out.At = u.EndedAt
	out.ObjectID = stackID.String()
	out.Changes = append(slices.Clone(e.Changes),
		audit.Change{Key: EndChangeUpdate, Old: nil, New: u.ID.String(), Layer: "", TakesEffect: ""})

	return out
}

// CheckEndEntry returns audit.ErrInvalidEntry when e is not the audit entry of
// the end of the update u of the stack with the ID stackID. A canceled u that
// did not start needs the entry of that end. Each other u needs the entry of a
// restore (CheckRestoreEntry). A store calls it in the transaction of the end
// of u, with the stack ID that the transaction resolved, before it writes.
//
// Defense in depth: the service builds the entry, and the store validates the
// entry and its namespace. This check stays so that a new caller of the store
// cannot end an update with the entry of another write, and it does not rely
// on them.
func CheckEndEntry(u Update, stackID ID, e audit.Entry) error {
	if u.Status != StatusCanceled || !u.StartedAt.IsZero() {
		return CheckRestoreEntry(u, stackID, e)
	}

	if u.EndReason == "" {
		return fmt.Errorf("%w: the end of an update that did not start needs a reason", audit.ErrInvalidEntry)
	}

	if e.Kind != audit.KindChange || e.Outcome != audit.OutcomeSuccess {
		return fmt.Errorf("%w: the entry of the end of an update must be a change with the outcome success",
			audit.ErrInvalidEntry)
	}

	if e.ObjectID != stackID.String() {
		return fmt.Errorf("%w: the entry of the end of an update names another stack", audit.ErrInvalidEntry)
	}

	for _, c := range e.Changes {
		if c.Key == EndChangeUpdate && c.New == u.ID.String() {
			return nil
		}
	}

	return fmt.Errorf("%w: the entry of the end of an update does not name the update", audit.ErrInvalidEntry)
}
