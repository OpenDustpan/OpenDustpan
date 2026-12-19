package ipallow

import (
	"context"
	"errors"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// MaxNamespacesWithList is the most namespaces that Store.NamespacesWithList
// returns. A read of more namespaces with a list fails with ErrTooManyLists.
const MaxNamespacesWithList = 1000

// ErrTooManyLists reports that more than MaxNamespacesWithList namespaces
// have a list. A caller fails closed: it does not cover every object.
var ErrTooManyLists = errors.New("ipallow: too many namespaces have an IP allowlist")

// Store is the read port of the lists of the namespaces. It is served by the SQL
// adapters from the same connection as the other ports.
type Store interface {
	// NamespaceList returns the list of the namespace ns: the value of the
	// setting SettingNamespace of the namespace. The zero List means the
	// namespace has no rule. It returns namespace.ErrNotFound for an unknown
	// namespace, and ErrInvalidList (wrapped) when the stored value does not
	// decode. The settings resource is the one write path of the list.
	NamespaceList(ctx context.Context, ns namespace.Name) (List, error)
	// NamespacesWithList returns each namespace that has a non-zero list,
	// with its list, in name order, and an empty slice when no namespace has
	// a list. It returns at most MaxNamespacesWithList namespaces; when more
	// namespaces have a list it returns ErrTooManyLists (wrapped) and no
	// namespace. It returns namespace.ErrInvalidName (wrapped) when a stored
	// name is not a valid namespace name, ErrInvalidList (wrapped) when a
	// stored list does not decode, and a wrapped store error when the read
	// fails. A caller fails closed on any error: it treats the set of left-out
	// namespaces as unknown and does not cover every object.
	NamespacesWithList(ctx context.Context) ([]NamedList, error)
}

// NamedList is the non-zero list of one namespace, as
// Store.NamespacesWithList returns it.
type NamedList struct {
	Namespace namespace.Name
	List      List
}
