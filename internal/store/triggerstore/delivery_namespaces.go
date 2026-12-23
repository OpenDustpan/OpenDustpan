package triggerstore

import "opendustpan.org/opendustpan/pkg/namespace"

// DueNamespace identifies a candidate for a fenced claim. It grants no authority.
type DueNamespace struct {
	ID   namespace.ID
	Name namespace.Name
}

// CheckDuePage accepts an empty initial cursor or a stable ID, even if deleted.
func CheckDuePage(after namespace.ID, limit int) error {
	const maxPageLimit = 1001 // Same bound as namespace page queries.
	if limit < 1 || limit > maxPageLimit {
		return namespace.ErrInvalidPage
	}
	if after != "" {
		if _, err := namespace.ParseID(after.String()); err != nil {
			return namespace.ErrInvalidID
		}
	}
	return nil
}

// ParseDueNamespace validates stored identities without returning raw values in errors.
func ParseDueNamespace(id, name string) (DueNamespace, error) {
	nsID, err := namespace.ParseID(id)
	if err != nil {
		return DueNamespace{}, namespace.ErrInvalidID
	}
	nsName, err := namespace.ParseName(name)
	if err != nil {
		return DueNamespace{}, namespace.ErrInvalidName
	}
	return DueNamespace{ID: nsID, Name: nsName}, nil
}
