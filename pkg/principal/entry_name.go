package principal

import (
	"slices"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Keys of the changes that name the service principal of a namespace that an
// entry is about.
const (
	EntryNameKey      = "principalName"
	EntryNamespaceKey = "principalNamespace"
)

// NameInEntry returns e with the short name and the namespace of the service
// principal of a namespace that e is about, as two changes. The object of such
// an entry holds only the ID, and nobody can look the ID up after a delete. An
// empty name returns e as it is: each other principal has a subject that a
// person can read. The values are labels for people, and the ID in the object
// is the reference.
func NameInEntry(e audit.Entry, name string, ns namespace.Name) audit.Entry {
	if name == "" {
		return e
	}

	e.Changes = append(slices.Clone(e.Changes),
		audit.Change{Key: EntryNameKey, Old: nil, New: name, Layer: "", TakesEffect: ""},
		audit.Change{Key: EntryNamespaceKey, Old: nil, New: ns.String(), Layer: "", TakesEffect: ""},
	)

	return e
}
