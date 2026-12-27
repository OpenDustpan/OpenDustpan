package access

import (
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Keys of the changes that name, in an audit entry, the service principal of a
// namespace that the object of the entry holds by ID.
const (
	EntryNameKey      = "principalName"
	EntryNamespaceKey = "principalNamespace"
)

// grantRefParts is the number of parts of a GrantRef: the grant, its subject,
// its role and its object.
const grantRefParts = 4

// NameEntryPrincipal returns e with the name and the namespace of the service
// principal of a namespace that its object names by ID, as two changes. The
// object can be the principal, a token of it, a grant that it holds, or a grant
// on it, which the service refuses at this time. The ID says nothing to a
// person, and nobody can look it up after a delete.
//
// nameOf returns the short name and the namespace for an ID, and an empty name
// for each other principal and for an unknown ID. A store calls
// NameEntryPrincipal for each entry that it appends, in the transaction of the
// append, so that no writer can forget the name.
//
// Only an entry of a change that succeeded gets a name. The object of a refused
// request can hold an ID that the caller chose, so a name there would tell the
// readers of one namespace the name of a principal of another one. The name
// replaces each value that the caller of the store set under the same keys. It
// is a label for people, and the ID in the object is the reference.
func NameEntryPrincipal(e audit.Entry, nameOf func(id string) (string, namespace.Name, error)) (audit.Entry, error) {
	e = withoutEntryName(e)

	if e.Kind != audit.KindChange || e.Outcome != audit.OutcomeSuccess {
		return e, nil
	}

	for _, id := range principalsOfRef(e.Object) {
		name, ns, err := nameOf(id)
		if err != nil {
			return audit.Entry{}, err
		}

		// Defense in depth: the grant checks of the service and of the store
		// keep a principal out of the grants of another namespace. This check
		// does not rely on them. It stays so that a planted grant cannot show
		// the name of a principal to the readers of another namespace.
		foreign := e.Namespace != audit.ServerScope && e.Namespace != ns
		if name == "" || foreign {
			continue
		}

		// The clone keeps the changes of the caller as they are: a caller can
		// make more than one entry from the same template.
		e.Changes = append(slices.Clone(e.Changes),
			audit.Change{Key: EntryNameKey, Old: nil, New: name, Layer: "", TakesEffect: ""},
			audit.Change{Key: EntryNamespaceKey, Old: nil, New: ns.String(), Layer: "", TakesEffect: ""},
		)

		return e, nil
	}

	return e, nil
}

// withoutEntryName returns e without the changes that only NameEntryPrincipal
// writes.
func withoutEntryName(e audit.Entry) audit.Entry {
	reserved := func(c audit.Change) bool {
		return c.Key == EntryNameKey || c.Key == EntryNamespaceKey
	}

	if slices.ContainsFunc(e.Changes, reserved) {
		e.Changes = slices.DeleteFunc(slices.Clone(e.Changes), reserved)
	}

	return e
}

// principalsOfRef returns the IDs of the principals that the audit object ref
// names. A grant can name two: its holder, and then the principal that it is
// on. At most one of them is a service principal of a namespace, because such a
// principal holds grants only inside its namespace, and a principal is an object
// of the installation.
func principalsOfRef(ref string) []string {
	refs := []string{ref}

	if strings.HasPrefix(ref, "grant:") {
		parts := strings.SplitN(ref, " ", grantRefParts)
		if len(parts) != grantRefParts {
			return nil
		}

		refs = []string{parts[1], parts[grantRefParts-1]}
	}

	var ids []string

	for _, r := range refs {
		if id := principalOfRef(r); id != "" {
			ids = append(ids, id)
		}
	}

	return ids
}

// principalOfRef returns the ID in "principal:<id>" or in
// "principal:<id>#<record>", for example a token of the principal, or an empty
// text for each other reference.
func principalOfRef(ref string) string {
	rest, ok := strings.CutPrefix(ref, string(SubjectPrincipal)+":")
	if !ok {
		return ""
	}

	id, _, _ := strings.Cut(rest, "#")

	return id
}
