package registrytest_test

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/registry/memholds"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/durable/durabletest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
	"opendustpan.org/opendustpan/pkg/registry/registrytest"
)

type key struct {
	addr    registry.Address
	version string
}

// mem is the reference adapter of Store. It runs the suite before any SQL
// adapter exists.
type mem struct {
	*memholds.Holds

	flagged  map[key][]string
	trust    *memKeys
	fences   map[namespace.Name]int64
	releases map[key]registry.Release
	entries  map[namespace.Name][]audit.Entry
	mu       sync.Mutex
}

func (m *mem) Publish(
	_ context.Context, r registry.Release, hold registry.BlobHold, fence namespace.Fence, e audit.Entry,
) error {
	if err := r.Validate(); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if fence.Namespace != r.Address.Namespace || m.fences[fence.Namespace] != fence.FailoverVersion {
		return namespace.ErrFenced
	}

	if r.KeyFingerprint != "" && !m.trust.holds(r.Address.Namespace, r.KeyFingerprint) {
		return registry.ErrKeyNotFound
	}

	k := key{r.Address, r.Version}
	if old, ok := m.releases[k]; ok {
		if old.SameContent(r) {
			m.End(fence.Namespace, hold)

			return nil
		}

		return registry.ErrVersionExists
	}

	if err := m.Commit(fence.Namespace, hold, r.FileHashes()); err != nil {
		return err
	}

	r.Archives = slices.Clone(r.Archives)
	m.releases[k] = r
	m.entries[r.Address.Namespace] = append(m.entries[r.Address.Namespace], e)

	return nil
}

func (m *mem) Get(_ context.Context, addr registry.Address, version string) (registry.Release, error) {
	if err := addr.Validate(); err != nil {
		return registry.Release{}, err
	}

	if err := registry.ValidateVersion(version); err != nil {
		return registry.Release{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	r, ok := m.releases[key{addr, version}]
	if !ok {
		return registry.Release{}, registry.ErrNotFound
	}

	return clone(r), nil
}

// clone copies the slice of a release, so a caller never shares the memory of
// the store.
func clone(r registry.Release) registry.Release {
	r.Archives = slices.Clone(r.Archives)

	return r
}

func (m *mem) List(_ context.Context, addr registry.Address) ([]registry.Release, error) {
	if err := addr.Validate(); err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var out []registry.Release

	for k := range m.releases {
		if k.addr == addr {
			out = append(out, clone(m.releases[k]))
		}
	}

	slices.SortFunc(out, func(a, b registry.Release) int { return registry.CompareVersions(a.Version, b.Version) })

	return out, nil
}

func (m *mem) Addresses(
	_ context.Context, ns namespace.Name, kind registry.Kind, after string, limit int,
) ([]registry.Address, string, error) {
	probe := registry.Address{Namespace: ns, Kind: kind, Name: "probe", System: ""}
	if kind == registry.KindModule {
		probe.System = "probe"
	}

	if err := probe.Validate(); err != nil {
		return nil, "", err
	}

	if limit < 1 || limit > registry.MaxAddressPage {
		return nil, "", fmt.Errorf("%w: limit %d", registry.ErrInvalid, limit)
	}

	// Defense in depth: the callers check the cursor too; the store refuses a
	// cursor that does not hold an address of the kind.
	cursor, err := registry.ParseAddressKey(ns, kind, after)
	if err != nil {
		return nil, "", err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	seen := map[registry.Address]bool{}

	for k := range m.releases {
		if k.addr.Namespace == ns && k.addr.Kind == kind {
			seen[k.addr] = true
		}
	}

	out := make([]registry.Address, 0, len(seen))
	for a := range seen {
		out = append(out, a)
	}

	slices.SortFunc(out, registry.CompareAddresses)

	if cursor.Name != "" {
		out = slices.DeleteFunc(out, func(a registry.Address) bool {
			return registry.CompareAddresses(a, cursor) <= 0
		})
	}

	// Read one address more than the page, as the SQL stores do, so that the
	// extra address tells whether a next page exists.
	out = out[:min(limit+1, len(out))]

	next := ""

	if len(out) > limit {
		out = out[:limit]
		next = registry.AddressKey(out[limit-1])
	}

	return out, next, nil
}

// newMem returns an empty store and its harness of the hold cases.
func newMem() registrytest.Harness {
	trust := &memKeys{
		fences:  map[namespace.Name]int64{},
		keys:    map[namespace.Name]map[string]registry.KeyRecord{},
		entries: map[namespace.Name][]audit.Entry{},
		mu:      sync.Mutex{},
	}
	m := &mem{
		Holds:    nil,
		flagged:  map[key][]string{},
		trust:    trust,
		fences:   map[namespace.Name]int64{},
		releases: map[key]registry.Release{},
		entries:  map[namespace.Name][]audit.Entry{},
		mu:       sync.Mutex{},
	}
	clock := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	ops := durabletest.NewMemAt(func() time.Time { return clock }).Store()

	m.Holds = &memholds.Holds{
		Lock: &m.mu,
		Fence: func(f namespace.Fence) error {
			if m.fences[f.Namespace] != f.FailoverVersion {
				return namespace.ErrFenced
			}

			return nil
		},
		ID:    memID,
		Named: m.named,
		Live: func(c durable.Claim) bool {
			op, err := ops.Get(context.Background(), c.Operation)

			return err == nil && op.State == durable.StateRunning && op.Claim.Token == c.Token &&
				op.Claim.Owner == c.Owner && clock.Before(op.Claim.ExpiresAt)
		},
		Append: func(e audit.Entry) { m.entries[e.Namespace] = append(m.entries[e.Namespace], e) },
	}

	return registrytest.Harness{
		Store: m,
		Keys:  trust,
		Namespace: func(_ *testing.T, name namespace.Name) namespace.Fence {
			m.mu.Lock()
			defer m.mu.Unlock()

			m.fences[name] = 1

			trust.mu.Lock()
			trust.fences[name] = 1
			trust.mu.Unlock()

			return namespace.Fence{Namespace: name, FailoverVersion: 1}
		},
		Entries: func(_ *testing.T, name namespace.Name) []audit.Entry {
			m.mu.Lock()
			defer m.mu.Unlock()

			trust.mu.Lock()
			defer trust.mu.Unlock()

			return append(slices.Clone(trust.entries[name]), m.entries[name]...)
		},
		ID:             func(_ *testing.T, name namespace.Name) namespace.ID { return memID(name) },
		Operations:     ops,
		ExpireHolds:    func(*testing.T) { m.Expire() },
		ExpireClaims:   func(*testing.T) { clock = clock.Add(time.Hour) },
		DamageReleases: nil,
		DamageCursor:   func(*testing.T) { m.Damage("no key") },
		Maintenance:    nil,
		HoldRows: func(_ *testing.T, name namespace.Name) []memholds.Row {
			return m.Rows(name)
		},
		KeepStoredFiles: nil,
		RefuseEntries:   nil,
		WhileLocked:     nil,
	}
}

// memID returns the ID of the namespace name in the store in memory.
func memID(name namespace.Name) namespace.ID { return namespace.ID("ns-" + name.String()) }

func TestMemStore(t *testing.T) {
	t.Parallel()

	registrytest.RunStore(t, func(*testing.T) registrytest.Harness { return newMem() })
}

func TestMemBlobHolds(t *testing.T) {
	t.Parallel()

	registrytest.RunBlobHolds(t, func(*testing.T) registrytest.Harness { return newMem() })
}

func TestVerifierSkeletonSkips(t *testing.T) {
	t.Parallel()

	registrytest.RunVerifier(t, func(*testing.T) registrytest.VerifierHarness {
		return registrytest.VerifierHarness{
			Verifier: nil, Key: registry.TrustedKey{Fingerprint: "", Armored: nil}, Sums: nil, Signature: nil,
			OtherKey: registry.TrustedKey{Fingerprint: "", Armored: nil},
		}
	})
}

// memKeys is the reference adapter of KeyStore.
type memKeys struct {
	fences  map[namespace.Name]int64
	keys    map[namespace.Name]map[string]registry.KeyRecord
	entries map[namespace.Name][]audit.Entry
	mu      sync.Mutex
}

func (m *memKeys) AddKey(_ context.Context, k registry.KeyRecord, fence namespace.Fence, e audit.Entry) error {
	if err := k.Validate(); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if fence.Namespace != k.Namespace {
		return namespace.ErrFenced
	}

	if err := m.fenced(fence); err != nil {
		return err
	}

	held := m.keys[k.Namespace]
	if old, ok := held[k.Key.Fingerprint]; ok {
		if bytes.Equal(old.Key.Armored, k.Key.Armored) {
			return nil
		}

		return registry.ErrKeyExists
	}

	if len(held) >= registry.MaxKeysPerNamespace {
		return registry.ErrKeyLimit
	}

	if held == nil {
		held = map[string]registry.KeyRecord{}
		m.keys[k.Namespace] = held
	}

	k.Key.Armored = slices.Clone(k.Key.Armored)
	held[k.Key.Fingerprint] = k
	m.entries[k.Namespace] = append(m.entries[k.Namespace], e)

	return nil
}

func (m *memKeys) RemoveKey(
	_ context.Context, ns namespace.Name, fingerprint string, fence namespace.Fence, e audit.Entry,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if fence.Namespace != ns {
		return namespace.ErrFenced
	}

	if err := m.fenced(fence); err != nil {
		return err
	}

	if _, ok := m.keys[ns][fingerprint]; !ok {
		return registry.ErrKeyNotFound
	}

	delete(m.keys[ns], fingerprint)
	m.entries[ns] = append(m.entries[ns], e)

	return nil
}

func (m *memKeys) Keys(_ context.Context, ns namespace.Name) ([]registry.KeyRecord, error) {
	if _, err := namespace.ParseName(ns.String()); err != nil {
		return nil, fmt.Errorf("%w: %w", registry.ErrInvalid, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]registry.KeyRecord, 0, len(m.keys[ns]))

	for _, k := range m.keys[ns] {
		k.Key.Armored = slices.Clone(k.Key.Armored)
		out = append(out, k)
	}

	slices.SortFunc(
		out,
		func(a, b registry.KeyRecord) int { return strings.Compare(a.Key.Fingerprint, b.Key.Fingerprint) },
	)

	return out, nil
}

// holds reports whether ns trusts the key with fingerprint.
func (m *memKeys) holds(ns namespace.Name, fingerprint string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	_, ok := m.keys[ns][fingerprint]

	return ok
}

func (m *memKeys) fenced(f namespace.Fence) error {
	if m.fences[f.Namespace] != f.FailoverVersion {
		return namespace.ErrFenced
	}

	return nil
}

func TestMemKeyStore(t *testing.T) {
	t.Parallel()

	registrytest.RunKeyStore(t, func(*testing.T) registrytest.KeyHarness {
		m := &memKeys{
			fences:  map[namespace.Name]int64{},
			keys:    map[namespace.Name]map[string]registry.KeyRecord{},
			entries: map[namespace.Name][]audit.Entry{},
			mu:      sync.Mutex{},
		}

		return registrytest.KeyHarness{
			Store: m,
			Namespace: func(_ *testing.T, name namespace.Name) namespace.Fence {
				m.mu.Lock()
				defer m.mu.Unlock()

				m.fences[name] = 1

				return namespace.Fence{Namespace: name, FailoverVersion: 1}
			},
			Entries: func(_ *testing.T, name namespace.Name) []audit.Entry {
				m.mu.Lock()
				defer m.mu.Unlock()

				return slices.Clone(m.entries[name])
			},
			Rename: nil,
			Purge:  nil,
		}
	})
}

func (m *mem) Move(
	_ context.Context,
	move registry.Move,
	fence namespace.Fence,
	e audit.Entry,
) error {
	addr, version := move.Address, move.Version
	if err := move.CheckTarget(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if addr.Namespace != fence.Namespace || m.fences[fence.Namespace] != fence.FailoverVersion {
		return namespace.ErrFenced
	}
	k := key{addr, version}
	rel, ok := m.releases[k]
	if !ok {
		return registry.ErrNotFound
	}
	updated, changed, err := rel.State.Transition(move.Target, e)
	if err != nil || !changed {
		return err
	}
	rel.State = move.Target
	m.releases[k] = rel
	m.entries[addr.Namespace] = append(m.entries[addr.Namespace], updated)
	return nil
}

func (m *mem) FlagProviderFile(
	_ context.Context,
	ref registry.FileRef,
	fence namespace.Fence,
	e audit.Entry,
) error {
	addr, version, sum := ref.Address, ref.Version, ref.SHA256
	m.mu.Lock()
	defer m.mu.Unlock()
	if addr.Kind != registry.KindProvider || addr.Validate() != nil || registry.ValidateVersion(version) != nil {
		return registry.ErrInvalid
	}
	if err := registry.ValidateSHA256(sum); err != nil {
		return err
	}
	if fence.Namespace != addr.Namespace || m.fences[addr.Namespace] != fence.FailoverVersion {
		return namespace.ErrFenced
	}
	if e.Namespace != fence.Namespace || e.Validate() != nil {
		return audit.ErrInvalidEntry
	}
	k := key{addr, version}
	rel, ok := m.releases[k]
	if !ok || !slices.Contains(rel.FileHashes(), sum) {
		return registry.ErrNotFound
	}
	if slices.Contains(m.flagged[k], sum) {
		return nil
	}
	m.flagged[k] = append(m.flagged[k], sum)
	slices.Sort(m.flagged[k])
	m.entries[addr.Namespace] = append(m.entries[addr.Namespace], e)
	return nil
}

func (m *mem) ProviderFileFlags(_ context.Context, addr registry.Address, version string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if addr.Kind != registry.KindProvider || addr.Validate() != nil || registry.ValidateVersion(version) != nil {
		return nil, registry.ErrInvalid
	}
	k := key{addr, version}
	if _, ok := m.releases[k]; !ok {
		return nil, registry.ErrNotFound
	}
	return slices.Clone(m.flagged[k]), nil
}

func (m *mem) ListUnflagged(ctx context.Context, addr registry.Address) ([]registry.Release, error) {
	rows, err := m.List(ctx, addr)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.DeleteFunc(rows, func(rel registry.Release) bool {
		version := rel.Version
		return len(m.flagged[key{addr, version}]) > 0
	}), nil
}

func (m *mem) PluginNamespaces(
	_ context.Context, name string, after namespace.Name, limit int,
) ([]namespace.Name, error) {
	if err := registry.CheckPluginNamespacesPage(name, after, limit); err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	out := []namespace.Name{}

	for k := range m.releases {
		a := k.addr
		if a.Kind == registry.KindPlugin && a.Name == name && a.Namespace > after &&
			!slices.Contains(out, a.Namespace) {
			out = append(out, a.Namespace)
		}
	}

	slices.Sort(out)

	return out[:min(limit, len(out))], nil
}

// named reports whether a release of the namespace id names the hash.
func (m *mem) named(id namespace.ID, hash string) bool {
	for k := range m.releases {
		if memID(k.addr.Namespace) == id && slices.Contains(m.releases[k].FileHashes(), hash) {
			return true
		}
	}

	return false
}
