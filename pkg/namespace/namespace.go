// Package namespace models namespaces, the unit of tenancy in OpenDustpan.
//
// A namespace is what Pulumi Cloud calls an organization. Every namespace is
// owned by exactly one installation, its primary installation, and carries a
// failover version that increases each time a promotion or a restore changes the namespace.
// Writes are fenced on that version so a write that started before the change
// cannot commit after it.
package namespace

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
)

// Sentinel errors returned by this package and by Store implementations.
var (
	// ErrNotFound reports that a namespace does not exist.
	ErrNotFound = errors.New("namespace not found")
	// ErrAlreadyExists reports that a namespace with the same name exists.
	ErrAlreadyExists = errors.New("namespace already exists")
	// ErrInvalidName reports a name that fails validation.
	ErrInvalidName = errors.New("invalid namespace name")
	// ErrInvalidID reports a namespace ID that fails validation.
	ErrInvalidID = errors.New("invalid namespace ID")
	// ErrInvalidInstallationName reports an installation name that fails validation.
	ErrInvalidInstallationName = errors.New("invalid installation name")
	// ErrNotHome reports a write attempted on an installation that is not the
	// primary installation of the namespace.
	ErrNotHome = errors.New("this installation is not the primary installation of the namespace")
	// ErrFenced reports a write rejected because its fence carries a stale
	// failover version: a promotion or a restore changed the namespace after the
	// write began.
	ErrFenced = errors.New(fencedCopy) //nolint:staticcheck // Copy that clients show as sent.
	// ErrInMaintenance reports a write that the store refused because the
	// installation is in maintenance mode. The store returns it before the write
	// begins, so it proves that the write changed nothing. The package maintenance
	// has the same value under its own name. It is here because the package stack
	// cannot import that package.
	ErrInMaintenance = errors.New("the installation is in maintenance mode")
	// ErrMissingDependency reports a Config without a required port.
	ErrMissingDependency = errors.New("missing dependency")
	// ErrUnavailable reports that the database does not answer. Adapters
	// return it without driver text. Callers must use errors.Is to check
	// for it, not string matching.
	ErrUnavailable = errors.New("database unavailable")
	// ErrUnreachable reports that the database cannot be reached: the
	// connection failed, the server shuts down, or the server refuses writes.
	// An error that wraps it also wraps ErrUnavailable. A slow statement or a
	// server with no free session wraps ErrUnavailable only, so background
	// work counts it as a failure and does not wait for it for ever.
	ErrUnreachable = errors.New("database unreachable")
	// ErrNoPaging reports a namespace store that does not page namespaces:
	// it does not implement Pager.
	ErrNoPaging = errors.New("the namespace store does not page namespaces")
	// ErrInvalidPage reports a page query with a limit outside 1 to
	// maxPageLimit.
	ErrInvalidPage = errors.New("invalid namespace page")
)

// fencedCopy is the text of ErrFenced. It is copy: clients show it as sent, so
// it is a sentence with a capital letter and a full stop.
const fencedCopy = "The namespace changed while this write ran. Run the command again."

// MaxNameLength is the longest namespace name, in bytes.
const MaxNameLength = 100

// maxIDLength is the longest namespace ID, prefix included.
const maxIDLength = 100

// maxPageLimit is the largest page size a page query can name. It holds one
// row more than the largest page a caller can ask for, so a handler that
// reads limit+1 to find the next page stays inside it.
const maxPageLimit = 1001

// Name is a validated namespace name.
type Name string

// ParseName validates s as a namespace name: 1 to 100 characters of ASCII
// letters, digits, '-', '_' and '.', not starting with '.' or '-'.
func ParseName(s string) (Name, error) {
	if err := ident.Check(s, MaxNameLength); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidName, err)
	}

	return Name(s), nil
}

// ParseNewName validates s as the name of a new namespace: the rule of
// ParseName, and not the form of a namespace ID. An address can hold a name or
// an ID, so a name with the form of an ID could reach another namespace. A
// namespace that already has such a name stays readable: a read uses ParseName.
func ParseNewName(s string) (Name, error) {
	name, err := ParseName(s)
	if err != nil {
		return "", err
	}

	if HasIDForm(s) {
		return "", fmt.Errorf(
			"%w: %q has the form of a namespace ID (%q and 20 lowercase letters or digits): use another name",
			ErrInvalidName, s, idPrefix,
		)
	}

	return name, nil
}

// String returns the name as a plain string.
func (n Name) String() string {
	return string(n)
}

// idPrefix starts every namespace ID.
const idPrefix = "ns-"

// idFormRE is the form of the IDs that NewID makes.
var idFormRE = regexp.MustCompile(`^` + idPrefix + `[a-z0-9]{20}$`)

// ID is the stable, opaque identifier of a namespace ("ns-..."). The server
// makes it when it creates the namespace, on the primary installation, and it never
// changes. A namespace that is created later under the name of a purged
// namespace gets a new ID, so rows that hold the old ID never reach the new
// namespace. The ID is not a secret, and it does not sort by time.
type ID string

// NewID returns a new namespace ID: the prefix "ns-" and 20 random lowercase
// letters and digits.
func NewID() ID {
	return ID(ident.NewID(idPrefix))
}

// HasIDForm reports whether s has the exact form of an ID that NewID makes: the
// prefix "ns-" and 20 lowercase letters and digits. A path that accepts an ID
// or a name uses it to tell the two apart. ParseID accepts more values.
func HasIDForm(s string) bool {
	return idFormRE.MatchString(s)
}

// ParseID validates s as a namespace ID: the prefix "ns-", then ASCII
// letters, digits, '-', '_' and '.', at most 100 characters in total.
func ParseID(s string) (ID, error) {
	if !strings.HasPrefix(s, idPrefix) || len(s) == len(idPrefix) || !ident.Valid(s, maxIDLength) {
		return "", fmt.Errorf("%w: %q", ErrInvalidID, s)
	}

	return ID(s), nil
}

// String returns the ID as a plain string.
func (id ID) String() string {
	return string(id)
}

// InstallationName identifies an installation, for example "eu-west". An
// operator sets it, and it is "local" by default.
type InstallationName string

// ParseInstallationName validates s as an installation name.
func ParseInstallationName(s string) (InstallationName, error) {
	if !ident.Valid(s, MaxNameLength) {
		return "", fmt.Errorf("%w: %q", ErrInvalidInstallationName, s)
	}

	return InstallationName(s), nil
}

// String returns the installation name as a plain string.
func (r InstallationName) String() string {
	return string(r)
}

// Namespace is the aggregate root for tenancy.
type Namespace struct {
	CreatedAt           time.Time
	ID                  ID
	Name                Name
	PrimaryInstallation InstallationName
	Overrides           Overrides
	FailoverVersion     int64
}

// Overrides are the switches that allow the overrides of ADR 44. Both are
// off by default. A namespace switch sets the outer bound of its units: a
// unit switch can only narrow it, so an override needs both to be on.
type Overrides struct {
	// Forced allows a forced state write and an unfenced force-unlock of a
	// client-encrypted state (unit:write-forced).
	Forced bool
	// Unlocked allows a write to an unlocked unit (unit:write-unlocked).
	Unlocked bool
}

// And returns the overrides that both o and other allow. A unit switch
// narrows its namespace switch with And.
func (o Overrides) And(other Overrides) Overrides {
	return Overrides{
		Forced:   o.Forced && other.Forced,
		Unlocked: o.Unlocked && other.Unlocked,
	}
}

// Fence returns the fencing token that writes inside this namespace must carry.
func (n Namespace) Fence() Fence {
	return Fence{Namespace: n.Name, FailoverVersion: n.FailoverVersion}
}

// Fence is the fencing token for writes inside a namespace. A Store must reject
// a write whose FailoverVersion does not match the namespace's current one.
type Fence struct {
	Namespace       Name
	FailoverVersion int64
}

// Store is the persistence port for namespaces. It is the root of the data:
// every SQL adapter serves all ports from one database connection, and
// dustpan.go already holds this port, so the readiness check reaches the
// database through it with no new option.
type Store interface {
	// CreateNamespace persists ns. It returns ErrInvalidID if ns.ID fails
	// ParseID, and ErrAlreadyExists if the name or the ID is taken. It returns
	// a VersionTooLowError if ns.FailoverVersion is below the highest version
	// that the installation used, which a restore stores. A store
	// never changes the ID of a namespace. A purge of a namespace deletes its
	// row. A later namespace of the same name has a new ID, so it gets no row
	// that holds the ID of the purged one.
	CreateNamespace(ctx context.Context, ns Namespace) error
	// GetNamespace returns the namespace called name, or ErrNotFound.
	GetNamespace(ctx context.Context, name Name) (Namespace, error)
	// ListNamespaces returns every namespace, ordered by name.
	ListNamespaces(ctx context.Context) ([]Namespace, error)
	// Ping returns nil when the database answers within ctx. It returns
	// ErrUnavailable otherwise. It never returns driver text.
	Ping(ctx context.Context) error
}

// Filter names which namespaces qualify for a page or a count. EveryNamespace
// builds the filter of every namespace except the left-out ones;
// NamedNamespaces builds the filter of the named namespaces only (unknown
// names are ignored; no name gives none). The zero Filter qualifies no
// namespace. The fields are unexported: a store reads the filter only
// through Every and Names, so that it cannot see the every-namespace case
// without its left-out namespaces.
type Filter struct {
	every  bool
	except []Name
	names  []Name
}

// EveryNamespace returns the filter of every namespace except the named
// ones. It keeps each left-out name once, in sorted order, and copies the
// input.
func EveryNamespace(except ...Name) Filter {
	names := slices.Clone(except)
	slices.Sort(names)

	return Filter{every: true, except: slices.Compact(names), names: nil}
}

// NamedNamespaces returns the filter of the named namespaces only. It keeps
// each name once, in the first order, and copies the input. No name gives
// the filter of no namespace.
func NamedNamespaces(names ...Name) Filter {
	return Filter{every: false, except: nil, names: dedupNames(names)}
}

// Every reports whether f qualifies every namespace, and returns a copy of
// the namespaces that it leaves out, in sorted order. A store that pages or
// counts every namespace leaves out each returned name in the same query. It
// returns nil and false for the filter of named namespaces.
func (f Filter) Every() ([]Name, bool) {
	if !f.every {
		return nil, false
	}

	return slices.Clone(f.except), true
}

// Names returns a copy of the named namespaces of f, never nil, so that an
// empty set matches nothing. It returns the empty set for the filter of
// every namespace: a store reads that case through Every.
func (f Filter) Names() []Name {
	if f.every {
		return []Name{}
	}

	out := make([]Name, 0, len(f.names))

	return append(out, f.names...)
}

// Key returns a text that is equal for two filters that qualify the same
// namespaces under the same rule, and different otherwise: the order of the
// names does not count. Each kind of filter has its own prefix, so the filter
// of one namespace named "all" never gives the key of the filter of every
// namespace.
func (f Filter) Key() string {
	if f.every {
		return "all:" + joinNames(f.except)
	}

	names := slices.Clone(f.names)
	slices.Sort(names)

	return "names:" + joinNames(names)
}

// joinNames joins names with a line feed, which no namespace name holds.
func joinNames(names []Name) string {
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, name.String())
	}

	return strings.Join(parts, "\n")
}

// PageQuery asks for one page of namespaces, in the order of
// ListNamespaces, which is the order of the name column of the store. After
// is the name of the last namespace of the page before, or empty for the
// first page. Limit is 1 to maxPageLimit. Filter names which namespaces
// qualify.
type PageQuery struct {
	After  Name
	Limit  int
	Filter Filter
}

// Pager reads namespaces one page at a time. It is an optional port: a
// Store that does not implement it answers ErrNoPaging through Service.
type Pager interface {
	// PageNamespaces returns at most Limit namespaces after After, in the
	// order of ListNamespaces, which is the order of the name column of the
	// store. Filter names which namespaces qualify.
	PageNamespaces(ctx context.Context, q PageQuery) ([]Namespace, error)
	// CountNamespaces returns how many namespaces qualify under Filter.
	CountNamespaces(ctx context.Context, f Filter) (int64, error)
}

// Config holds the dependencies of a Service.
type Config struct {
	Store        Store
	Now          func() time.Time
	Installation InstallationName
}

// Service implements the namespace use cases.
type Service struct {
	store        Store
	now          func() time.Time
	installation InstallationName
}

// NewService returns a Service. Store and Installation are required; Now defaults to time.Now.
func NewService(cfg Config) (*Service, error) {
	if cfg.Store == nil {
		return nil, fmt.Errorf("%w: namespace store", ErrMissingDependency)
	}

	if _, err := ParseInstallationName(cfg.Installation.String()); err != nil {
		return nil, err
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	return &Service{store: cfg.Store, now: now, installation: cfg.Installation}, nil
}

// VersionTooLowError reports a new namespace with a failover version below the
// highest one that the installation used. A process from before a restore can
// hold such a version, so a namespace that takes it again would accept the
// writes of that process.
type VersionTooLowError struct {
	// Version is the version of the new namespace.
	Version int64
	// Least is the lowest version that the store accepts now.
	Least int64
}

// Error implements error.
func (e *VersionTooLowError) Error() string {
	return fmt.Sprintf("the failover version %d of a new namespace is in use: use %d or higher", e.Version, e.Least)
}

// createTries is the number of tries of CreateWith. The first refusal names the
// version to use, so only a restore between two tries needs one more.
const createTries = 4

// CreateWith makes the namespace of New for name and gives it to write, which
// stores it. When the store refuses the failover version with a
// VersionTooLowError, it calls write again with the version that the error
// names. So the namespace that it returns is the one that write stored. It
// returns the error of write unchanged. write must store nothing when it
// returns an error.
func (s *Service) CreateWith(
	ctx context.Context, name Name, write func(ctx context.Context, ns Namespace) error,
) (Namespace, error) {
	ns, err := s.New(name)
	if err != nil {
		return Namespace{}, err
	}

	for try := 1; ; try++ {
		err := write(ctx, ns)
		if err == nil {
			return ns, nil
		}

		low, ok := errors.AsType[*VersionTooLowError](err)
		if !ok || try == createTries {
			return Namespace{}, err
		}

		ns.FailoverVersion = low.Least
	}
}

// New returns the namespace that Create stores for name: a new ID, with the
// service's installation as primary installation, at failover version 1,
// created now. The create time is in UTC at millisecond precision, the precision that the store keeps, so the
// answer of a create equals a later read. It stores nothing, so a caller can
// store it with other rows in one transaction. It returns ErrInvalidName for a
// name that ParseNewName refuses. Use CreateWith after a restore.
func (s *Service) New(name Name) (Namespace, error) {
	// Defense in depth: the HTTP handler and the access service check the name
	// too. This check stays so that a new caller cannot make a namespace whose
	// name has the form of an ID. It does not rely on them.
	if _, err := ParseNewName(name.String()); err != nil {
		return Namespace{}, err
	}

	return Namespace{
		CreatedAt:           s.now().UTC().Truncate(time.Millisecond),
		ID:                  NewID(),
		Name:                name,
		PrimaryInstallation: s.installation,
		FailoverVersion:     1,
		Overrides:           Overrides{Forced: false, Unlocked: false},
	}, nil
}

// Create creates a namespace whose primary installation is the service's
// installation. Its failover version is 1, or the highest version that the
// installation used when a restore ran before.
func (s *Service) Create(ctx context.Context, name Name) (Namespace, error) {
	ns, err := s.CreateWith(ctx, name, s.store.CreateNamespace)
	if err != nil {
		return Namespace{}, fmt.Errorf("create namespace %q: %w", name, err)
	}

	return ns, nil
}

// Get returns the namespace called name.
func (s *Service) Get(ctx context.Context, name Name) (Namespace, error) {
	ns, err := s.store.GetNamespace(ctx, name)
	if err != nil {
		return Namespace{}, fmt.Errorf("get namespace %q: %w", name, err)
	}

	return ns, nil
}

// List returns every namespace, ordered by name.
func (s *Service) List(ctx context.Context) ([]Namespace, error) {
	namespaces, err := s.store.ListNamespaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("list namespaces: %w", err)
	}

	return namespaces, nil
}

// PageNamespaces returns one page of namespaces through the Pager port of
// the store. It returns ErrInvalidPage when the limit is not 1 to
// maxPageLimit, and ErrNoPaging when the store does not implement Pager.
// The constructors of Filter keep each name once.
func (s *Service) PageNamespaces(ctx context.Context, q PageQuery) ([]Namespace, error) {
	if q.Limit < 1 || q.Limit > maxPageLimit {
		return nil, fmt.Errorf("%w: limit %d is not 1 to %d", ErrInvalidPage, q.Limit, maxPageLimit)
	}

	pager, ok := s.store.(Pager)
	if !ok {
		return nil, ErrNoPaging
	}

	page, err := pager.PageNamespaces(ctx, PageQuery{
		After:  q.After,
		Limit:  q.Limit,
		Filter: q.Filter,
	})
	if err != nil {
		return nil, fmt.Errorf("page namespaces: %w", err)
	}

	return page, nil
}

// CountNamespaces returns how many namespaces qualify under Filter through
// the Pager port of the store. It returns ErrNoPaging when the store does
// not implement Pager. The constructors of Filter keep each name once.
func (s *Service) CountNamespaces(ctx context.Context, f Filter) (int64, error) {
	pager, ok := s.store.(Pager)
	if !ok {
		return 0, ErrNoPaging
	}

	total, err := pager.CountNamespaces(ctx, f)
	if err != nil {
		return 0, fmt.Errorf("count namespaces: %w", err)
	}

	return total, nil
}

// dedupNames returns the names of in without duplicates, keeping the first
// order. It builds a new slice, so in is not modified.
func dedupNames(in []Name) []Name {
	out := make([]Name, 0, len(in))
	seen := make(map[Name]struct{}, len(in))

	for _, name := range in {
		if _, ok := seen[name]; ok {
			continue
		}

		seen[name] = struct{}{}
		out = append(out, name)
	}

	return out
}

// WritableHere returns the namespace if this installation may write to it. It returns
// ErrNotHome when another installation is the primary installation of the namespace.
func (s *Service) WritableHere(ctx context.Context, name Name) (Namespace, error) {
	ns, err := s.Get(ctx, name)
	if err != nil {
		return Namespace{}, err
	}

	if ns.PrimaryInstallation != s.installation {
		return Namespace{}, fmt.Errorf("%w: %q has primary installation %q", ErrNotHome, name, ns.PrimaryInstallation)
	}

	return ns, nil
}
