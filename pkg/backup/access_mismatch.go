package backup

import (
	"fmt"
	"strings"
)

// maxMismatchItems bounds each list in the text of an AccessMismatchError.
const maxMismatchItems = 10

// NamespaceMismatchError is one namespace that a kept access row names and that is
// not the same namespace in the backup.
type NamespaceMismatchError struct {
	Name string
	// LiveID is the ID of the namespace now. It is empty when no namespace of
	// the live data has the name.
	LiveID string
	// BackupID is the ID of the namespace with that name in the backup. It is
	// empty when the backup holds no namespace with the name.
	BackupID string
}

// AccessMismatchError carries the facts of ErrRestoreAccessMismatch for a
// restore that keeps the current access tables: the namespaces that are not
// the same in the backup, and the other objects that the backup does not hold.
// At least one of the lists has an item.
type AccessMismatchError struct {
	Namespaces []NamespaceMismatchError
	// Objects describes each grant whose object the backup does not hold.
	Objects []string
}

// Error names each namespace with both IDs, each other object, and the next
// step. It names at most maxMismatchItems of each.
func (e *AccessMismatchError) Error() string {
	items := make([]string, 0, len(e.Namespaces))
	for _, ns := range e.Namespaces {
		items = append(items, ns.Error())
	}

	parts := append(boundItems(items), boundItems(e.Objects)...)

	return "This restore keeps the current access tables, and they do not agree with the backup: " +
		strings.Join(parts, "; ") + ". The live data did not change. " +
		"Ask a site administrator, who holds server:restore-access, to restore this backup. " +
		"That restore also replaces the current access tables."
}

// Is reports whether target is ErrRestoreAccessMismatch.
func (e *AccessMismatchError) Is(target error) bool {
	return target == ErrRestoreAccessMismatch
}

// Error states the ID of the namespace in the live data and in the backup. The
// ID of the backup is input from outside the process, so the text quotes and
// shortens each value: no value writes a line into a log.
func (m NamespaceMismatchError) Error() string {
	live, held := "has no live ID", "is not in the backup"

	if m.LiveID != "" {
		live = fmt.Sprintf("has the live ID %.128q", m.LiveID)
	}

	if m.BackupID != "" {
		held = fmt.Sprintf("has the ID %.128q in the backup", m.BackupID)
	}

	return fmt.Sprintf("namespace %.128q %s and %s", m.Name, live, held)
}

// boundItems returns the first maxMismatchItems of items and the count of the
// others.
func boundItems(items []string) []string {
	if len(items) <= maxMismatchItems {
		return items
	}

	out := append([]string(nil), items[:maxMismatchItems]...)

	return append(out, fmt.Sprintf("%d more", len(items)-maxMismatchItems))
}
