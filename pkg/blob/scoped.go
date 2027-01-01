package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrOutOfScope reports a key or a prefix outside the scope of a Scoped
// view. The view returns it before any call to the store, also for a key that
// fails validation. The error holds no key, so it shows nothing about the
// namespace that owns the key.
var ErrOutOfScope = errors.New("blob key out of scope")

// ErrNilStore reports a Scoped view made without a store.
var ErrNilStore = errors.New("scoped blob view needs a store")

// namespacesDir starts the prefix of every namespace.
const namespacesDir = "namespaces/"

// Scoped is a view of a Store for one directory of keys, for example the
// directory of one namespace. It refuses each key outside the prefix
// "namespaces/<namespace ID>/" of the namespace, or outside the prefix that
// NewScopedPrefix got, with ErrOutOfScope, before any call to the store. It implements Store, so a domain service of a
// namespace takes
// the view where it took the store.
type Scoped struct {
	store Store
	// prefix is "namespaces/<namespace ID>/", with the trailing slash.
	prefix string
}

var _ Store = (*Scoped)(nil)

// NewScoped returns the view of s for the namespace id. It returns
// ErrNilStore when s is nil, and ErrInvalidKey when id cannot be part of a
// key (for example an ID with an upper-case letter).
func NewScoped(s Store, id namespace.ID) (*Scoped, error) {
	if s == nil {
		return nil, ErrNilStore
	}

	prefix, err := NamespacePrefix(id)
	if err != nil {
		return nil, err
	}

	return &Scoped{store: s, prefix: prefix}, nil
}

// NamespacePrefix returns the prefix of every blob key of the namespace id:
// "namespaces/<namespace ID>/". It returns ErrInvalidKey when id cannot be part
// of a key.
func NamespacePrefix(id namespace.ID) (string, error) {
	// The messages below hold no namespace ID: the ID of a wrong value could
	// be the ID of another namespace, and an error often reaches a log.
	if _, err := namespace.ParseID(id.String()); err != nil {
		return "", fmt.Errorf("%w: the namespace ID is not valid", ErrInvalidKey)
	}

	prefix := namespacesDir + id.String() + "/"

	if _, err := ParseKey(prefix + "x"); err != nil {
		return "", fmt.Errorf("%w: the namespace ID cannot be part of a key", ErrInvalidKey)
	}

	return prefix, nil
}

// NewScopedPrefix returns the view of s for the directory prefix, which ends
// with a slash, for example "store-checks/<check ID>/". It returns
// ErrNilStore when s is nil, and ErrInvalidKey when prefix has no trailing
// slash or is not a valid directory of keys. The view refuses each key
// outside prefix with ErrOutOfScope, as the view of a namespace does.
func NewScopedPrefix(s Store, prefix string) (*Scoped, error) {
	if s == nil {
		return nil, ErrNilStore
	}

	dir, ok := strings.CutSuffix(prefix, "/")
	if !ok || dir == "" {
		return nil, fmt.Errorf("%w: the scope prefix needs a trailing slash", ErrInvalidKey)
	}

	if _, err := ParseKey(dir); err != nil {
		return nil, fmt.Errorf("%w: the scope prefix is not a valid directory", ErrInvalidKey)
	}

	return &Scoped{store: s, prefix: prefix}, nil
}

// Prefix returns the key prefix of the view: "namespaces/<namespace ID>/".
func (v *Scoped) Prefix() string {
	return v.prefix
}

// Key returns the key for rel inside the scope of the view. It returns
// ErrInvalidKey when the joined key is not a valid key.
func (v *Scoped) Key(rel string) (Key, error) {
	return ParseKey(v.prefix + rel)
}

// Put stores r under key. It returns ErrOutOfScope, and does not read r,
// when key is outside the scope.
func (v *Scoped) Put(ctx context.Context, key Key, r io.Reader) error {
	if !v.inScope(key) {
		return ErrOutOfScope
	}

	return v.store.Put(ctx, key, r)
}

// Get opens the object under key. It returns ErrOutOfScope when key is
// outside the scope.
func (v *Scoped) Get(ctx context.Context, key Key) (io.ReadCloser, error) {
	if !v.inScope(key) {
		return nil, ErrOutOfScope
	}

	return v.store.Get(ctx, key)
}

// Delete removes the object under key. It returns ErrOutOfScope when key is
// outside the scope.
func (v *Scoped) Delete(ctx context.Context, key Key) error {
	if !v.inScope(key) {
		return ErrOutOfScope
	}

	return v.store.Delete(ctx, key)
}

// ListPage returns one page of the objects under req.Prefix, which must name
// a directory inside the scope, with or without a trailing slash. The empty
// prefix, and a prefix that is the parent of the scope or only a string
// prefix of it, return ErrOutOfScope. If the store returns a key outside the
// scope, ListPage returns ErrOutOfScope and no objects.
func (v *Scoped) ListPage(ctx context.Context, req PageRequest) (Page, error) {
	dir := strings.TrimSuffix(req.Prefix, "/")

	if !v.dirInScope(dir) {
		return Page{}, ErrOutOfScope
	}

	// Defense in depth: the adapters validate the request too, and a cache or a
	// fault wrapper sends it on unchanged. These checks stay so that a chain of
	// stores with one layer that forgets to validate cannot list from a limit
	// or from a position that the port refuses, or from a key of another
	// namespace. They do not rely on the store under the view.
	if err := req.Validate(); err != nil {
		return Page{}, err
	}

	if req.After != "" && !v.inScope(req.After) {
		return Page{}, ErrOutOfScope
	}

	page, err := v.store.ListPage(ctx, req)
	if err != nil {
		return Page{}, err
	}

	// Defense in depth: the store lists only under the prefix. This check stays so
	// that an adapter with a listing fault cannot show a key of another namespace.
	for i := range page.Objects {
		if !v.inScope(page.Objects[i].Key) {
			return Page{}, ErrOutOfScope
		}
	}

	if page.Next != "" && !v.inScope(page.Next) {
		return Page{}, ErrOutOfScope
	}

	return page, nil
}

// Ping checks the store. It takes no key, so the scope does not apply.
func (v *Scoped) Ping(ctx context.Context) error {
	return v.store.Ping(ctx)
}

// inScope reports whether key is a valid key inside the prefix of the view.
// The check is on whole segments: "namespaces/<id>x/..." does not match.
//
// Defense in depth: the callers build keys with ParseKey, and the adapters
// validate keys too. This check stays so that a Key made with a plain
// conversion, which skips validation, still cannot leave the scope.
func (v *Scoped) inScope(key Key) bool {
	s := key.String()

	if len(s) <= len(v.prefix) || !strings.HasPrefix(s, v.prefix) {
		return false
	}

	_, err := ParseKey(s)

	return err == nil
}

// dirInScope reports whether dir, a directory without a trailing slash, is
// the scope directory or a valid directory inside it.
func (v *Scoped) dirInScope(dir string) bool {
	if dir == strings.TrimSuffix(v.prefix, "/") {
		return true
	}

	if !strings.HasPrefix(dir, v.prefix) {
		return false
	}

	_, err := ParseKey(dir)

	return err == nil
}
