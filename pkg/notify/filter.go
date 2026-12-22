package notify

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"opendustpan.org/opendustpan/internal/ident"
)

// EntryKind is the kind of an object entry of a filter.
type EntryKind string

// The kinds of an object entry.
const (
	// EntryUnit names one unit by its stable ID.
	EntryUnit EntryKind = "unit"
	// EntryCollection names one collection by its stable ID. It selects the
	// notifications of each unit that the collection holds when the
	// dispatcher routes the notification.
	EntryCollection EntryKind = "collection"
	// EntrySettings selects the notices about the sinks and the
	// subscriptions of the scope (NotificationsObject). It has no ID: the
	// scope of the subscription names the namespace.
	EntrySettings EntryKind = "settings"
)

// The tools that a filter can select.
const (
	ToolPulumi   = "pulumi"
	ToolOpenTofu = "opentofu"
)

// Bounds of an object entry.
const (
	// MaxEntryIDLen caps the stable ID of an object entry, in bytes.
	MaxEntryIDLen = 64
	// MaxEntryReferenceLen caps the reference of an object entry, in bytes.
	MaxEntryReferenceLen = 512
)

// The prefixes of the stable IDs that an object entry names.
const (
	stackIDPrefix      = "stk-"
	workspaceIDPrefix  = "ws-"
	collectionIDPrefix = "col-"
)

// FilterTools returns the tools that a filter can select, in a fixed order.
func FilterTools() []string {
	return []string{ToolOpenTofu, ToolPulumi}
}

// ObjectEntry is one object entry of a filter: a unit or a collection by its
// stable ID, or the settings of the scope. Only NewObjectEntry makes an entry,
// so an entry with a name in place of an ID, or with an unknown kind, cannot
// exist. The reference is a label for people, and never decides a match. A
// missing entry names a unit or a collection that the namespace no longer
// holds: the read of a subscription marks it, and it matches nothing.
type ObjectEntry struct {
	kind      EntryKind
	id        string
	reference string
	missing   bool
}

// NewObjectEntry returns the entry of kind with the stable ID id. It returns
// ErrInvalid for an unknown kind, for a unit ID that does not start with
// "stk-" or "ws-", for a collection ID that does not start with "col-", for an
// ID that has a character other than an ASCII letter, a digit, '-', '_' or
// '.', for an ID of more than MaxEntryIDLen bytes, and for a settings entry
// with an ID. So a name, a reference or a pattern such as "opentofu:shop/*" is
// never an entry.
func NewObjectEntry(kind EntryKind, id string) (ObjectEntry, error) {
	e := ObjectEntry{kind: kind, id: id, reference: "", missing: false}
	if err := e.check(); err != nil {
		return ObjectEntry{}, err
	}

	return e, nil
}

// validPrefixedID reports whether id is prefix and at least one more character
// of the grammar of ident.Valid, of at most MaxEntryIDLen bytes.
func validPrefixedID(id, prefix string) bool {
	return strings.HasPrefix(id, prefix) && len(id) > len(prefix) && ident.Valid(id, MaxEntryIDLen)
}

// validReference returns ErrInvalid for a reference of more than
// MaxEntryReferenceLen bytes, or with a character that is not printable.
func validReference(ref string) error {
	if len(ref) > MaxEntryReferenceLen {
		return fmt.Errorf("%w: the reference of a filter entry has at most %d bytes", ErrInvalid,
			MaxEntryReferenceLen)
	}

	for _, r := range ref {
		if !unicode.IsPrint(r) {
			return fmt.Errorf("%w: the reference of a filter entry has a character that is not printable",
				ErrInvalid)
		}
	}

	return nil
}

// Kind returns the kind of the entry.
func (e ObjectEntry) Kind() EntryKind { return e.kind }

// ID returns the stable ID of the entry, or "" for a settings entry.
func (e ObjectEntry) ID() string { return e.id }

// Reference returns the label of the entry for people, or "".
func (e ObjectEntry) Reference() string { return e.reference }

// Missing reports whether the read of the subscription found no unit or
// collection with the ID of the entry.
func (e ObjectEntry) Missing() bool { return e.missing }

// WithReference returns e with the label ref. It returns ErrInvalid for a
// label that validReference refuses. The label never decides a match.
func (e ObjectEntry) WithReference(ref string) (ObjectEntry, error) {
	if err := validReference(ref); err != nil {
		return ObjectEntry{}, err
	}

	e.reference = ref

	return e, nil
}

// AsMissing returns e marked as missing, with no label.
func (e ObjectEntry) AsMissing() ObjectEntry {
	e.reference = ""
	e.missing = true

	return e
}

// check returns ErrInvalid for an entry that NewObjectEntry refuses.
func (e ObjectEntry) check() error {
	switch e.kind {
	case EntryUnit:
		if !validPrefixedID(e.id, stackIDPrefix) && !validPrefixedID(e.id, workspaceIDPrefix) {
			return fmt.Errorf("%w: a unit entry names the stable ID of a unit (stk- or ws-), not %s",
				ErrInvalid, ident.Echo(e.id))
		}
	case EntryCollection:
		if !validPrefixedID(e.id, collectionIDPrefix) {
			return fmt.Errorf("%w: a collection entry names the stable ID of a collection (col-), not %s",
				ErrInvalid, ident.Echo(e.id))
		}
	case EntrySettings:
		if e.id != "" {
			return fmt.Errorf("%w: a settings entry has no ID", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: unknown filter entry kind %s: use unit, collection or settings", ErrInvalid,
			ident.Echo(string(e.kind)))
	}

	return validReference(e.reference)
}

// Filter selects the notifications of a subscription. A type entry is a
// type, or a prefix that ends in ".*", for example "job.*". Objects and Tools
// select the object: a notification matches when one object entry or one
// tool selects it. An object entry names a unit or a collection by its stable
// ID, or the settings of the scope. A tool selects each unit of that tool. No
// name decides a match. An empty type list selects every type; empty Objects
// and Tools select every object. MinSeverity drops the notifications below
// it.
type Filter struct {
	Types       []string
	Objects     []ObjectEntry
	Tools       []string
	MinSeverity Severity
}

// Validate returns ErrInvalid for a filter with too many entries, with a type
// entry that names no type of the catalog, with an object entry that
// NewObjectEntry refuses (the zero entry too), with an entry or a tool twice,
// or with a tool that FilterTools does not list.
func (f Filter) Validate() error {
	if len(f.Types) > MaxFilterEntries || len(f.Objects) > MaxFilterEntries || len(f.Tools) > MaxFilterEntries {
		return fmt.Errorf("%w: a filter has at most %d types, %d objects and %d tools", ErrInvalid,
			MaxFilterEntries, MaxFilterEntries, MaxFilterEntries)
	}

	for _, t := range f.Types {
		if !matchesAnyType(t) {
			return fmt.Errorf("%w: filter entry %q names no notification type", ErrInvalid, t)
		}
	}

	if err := f.validateObjects(); err != nil {
		return err
	}

	return f.validateTools()
}

// NeedsUnit reports whether a match of f reads the unit of the notification:
// f has a tool, a unit entry or a collection entry.
func (f Filter) NeedsUnit() bool {
	if len(f.Tools) > 0 {
		return true
	}

	return slices.ContainsFunc(f.Objects, func(e ObjectEntry) bool { return e.kind != EntrySettings })
}

// FilterUnit is what a match reads of the unit of a notification when the
// dispatcher routes it: the stable ID, the tool, the reference as a label, and
// the stable ID of the collection that holds the unit, or "" for none. The
// zero FilterUnit is no unit: the notification is not about a live unit of
// its scope.
type FilterUnit struct {
	ID           string
	Tool         string
	Reference    string
	CollectionID string
}

// Match reports whether f selects n. u is the unit with the stable ID
// n.ObjectID, as FilterObjects.FilterUnit read it when the dispatcher routed
// n, or the zero FilterUnit when n is not about a live unit of its scope.
func (f Filter) Match(n Notification, u FilterUnit) bool {
	if n.Severity < f.MinSeverity || !matchList(f.Types, string(n.Type), ".*") {
		return false
	}

	if len(f.Objects) == 0 && len(f.Tools) == 0 {
		return true
	}

	// Defense in depth: the router reads u by n.ObjectID and checks its ID.
	// This check stays so that a unit of another notification, or a
	// notification with no object ID, never matches a unit, a collection or a
	// tool, also when a new caller builds u itself.
	unit := n.ObjectID != "" && u.ID == n.ObjectID

	if slices.ContainsFunc(f.Objects, func(e ObjectEntry) bool { return e.matches(n, u, unit) }) {
		return true
	}

	return unit && u.Tool != "" && slices.Contains(f.Tools, u.Tool)
}

func (f Filter) validateObjects() error {
	seen := make(map[[2]string]bool, len(f.Objects))

	for _, e := range f.Objects {
		// Defense in depth: NewObjectEntry checks each entry, and the store
		// codec checks each stored entry. This check stays so that a zero
		// entry, or one that a caller builds in this package, never reaches a
		// store or a match.
		if err := e.check(); err != nil {
			return err
		}

		key := [2]string{string(e.kind), e.id}
		if seen[key] {
			return fmt.Errorf("%w: the filter names the %s entry %s twice", ErrInvalid, e.kind, ident.Echo(e.id))
		}

		seen[key] = true
	}

	return nil
}

func (f Filter) validateTools() error {
	for i, t := range f.Tools {
		if !slices.Contains(FilterTools(), t) {
			return fmt.Errorf("%w: unknown tool %s: use %s", ErrInvalid, ident.Echo(t),
				strings.Join(FilterTools(), " or "))
		}

		if slices.Contains(f.Tools[:i], t) {
			return fmt.Errorf("%w: the filter names the tool %s twice", ErrInvalid, t)
		}
	}

	return nil
}

// matches reports whether the entry e selects n. unit says that u is the unit
// of n.
func (e ObjectEntry) matches(n Notification, u FilterUnit, unit bool) bool {
	switch e.kind {
	case EntrySettings:
		return n.Object == NotificationsObject(n.Scope)
	case EntryUnit:
		return unit && !e.missing && e.id == u.ID
	case EntryCollection:
		return unit && !e.missing && u.CollectionID != "" && e.id == u.CollectionID
	default:
		// An entry of an unknown kind matches nothing: fail closed.
		return false
	}
}

// FilterObjects reads the units and the collections that filters name. Both
// SQL stores implement it, and run the suite notifytest.RunFilterObjects.
type FilterObjects interface {
	// FilterUnit returns the live unit with the stable ID id in the
	// namespace of scope. It returns ErrNotFound when that namespace holds no
	// live unit with this ID: the ID is unknown, the unit is deleted, or the
	// unit is in another namespace or in a namespace with the same name and
	// another ID. It returns ErrInvalid for the server scope.
	FilterUnit(ctx context.Context, scope Scope, id string) (FilterUnit, error)
	// FilterReference returns the current reference of the unit or the
	// collection that e names in the namespace of scope: "<tool>:<namespace>/
	// <name>" for a unit and "<namespace>/<name>" for a collection, and ""
	// for a settings entry. It returns ErrNotFound and ErrInvalid as
	// FilterUnit does, and ErrInvalid for an entry of an unknown kind.
	FilterReference(ctx context.Context, scope Scope, e ObjectEntry) (string, error)
}

// ValidUnitID reports whether id has the grammar of the stable ID of a unit.
// A router reads no unit for an object ID that is not one.
func ValidUnitID(id string) bool {
	return validPrefixedID(id, stackIDPrefix) || validPrefixedID(id, workspaceIDPrefix)
}

// ValidCollectionID reports whether id has the grammar of the stable ID of a
// collection.
func ValidCollectionID(id string) bool {
	return validPrefixedID(id, collectionIDPrefix)
}

func matchList(list []string, v, wildcard string) bool {
	if len(list) == 0 {
		return true
	}

	for _, p := range list {
		if prefix, ok := strings.CutSuffix(p, wildcard); ok {
			if strings.HasPrefix(v, prefix+wildcard[:1]) {
				return true
			}

			continue
		}

		if p == v {
			return true
		}
	}

	return false
}

func matchesAnyType(entry string) bool {
	for _, t := range Types() {
		if matchList([]string{entry}, string(t), ".*") {
			return true
		}
	}

	return false
}
