package unitsettingstest_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/unitsettings"
	"opendustpan.org/opendustpan/pkg/unitsettings/unitsettingstest"
)

// memFence is the failover version of a namespace in memory.
const memFence = 5

// memSpace is one namespace of memStore: its units, records, defaults and the
// audit entries of its writes.
type memSpace struct {
	units   map[string]string // stable ID to reference text
	records map[string]unitsettings.Settings
	// attached are the IDs of the attachments of each object, by its text.
	attached map[string][]string
	defaults unitsettings.NamespaceDefaults
	audit    []audit.Entry
	// collections are the live collections by name, members the collection name of
	// each unit ID, and levels the defaults by collection ID.
	collections map[string]identity.Object
	members     map[string]string
	levels      map[string]unitsettings.CollectionDefaults
	made        int
}

// memStore is a unitsettings.Store in memory. It proves that the cases hold
// for a correct adapter.
type memStore struct {
	spaces  map[namespace.Name]*memSpace
	records *idempotencytest.Memory
	mu      sync.Mutex
}

var _ unitsettings.Store = (*memStore)(nil)

func newMemStore() *memStore {
	return &memStore{spaces: map[namespace.Name]*memSpace{}, records: idempotencytest.NewMemory(), mu: sync.Mutex{}}
}

// Get implements unitsettings.Store.
func (m *memStore) Get(_ context.Context, unit identity.Object) (unitsettings.Settings, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	sp, ok := m.spaces[unit.Namespace()]
	if !ok || sp.units[unit.UnitID()] != unit.String() {
		return zeroSettings(), unitsettings.ErrUnknownUnit
	}

	s, ok := sp.records[unit.UnitID()]
	if !ok {
		return zeroSettings(), unitsettings.ErrNotFound
	}

	return s, nil
}

// approve sets the approved location of s, as the SQL adapters do in the
// transaction of the write.
func (sp *memSpace) approve(before, s *unitsettings.Settings) error {
	held := slices.Concat(
		sp.attached[identity.NamespaceObject(s.Unit.Namespace()).String()], sp.attached[s.Unit.String()],
	)

	approved, err := unitsettings.Approve(before, s, held)
	if err != nil {
		return err
	}

	s.Approved, s.Approval = approved, nil

	return nil
}

// Put implements unitsettings.Store.
func (m *memStore) Put(
	ctx context.Context, s *unitsettings.Settings, expected int64, fence namespace.Fence, e audit.Entry,
) (unitsettings.PutResult, error) {
	canonical := s.Canonical()
	s = &canonical

	if err := s.Validate(); err != nil {
		return unitsettings.PutResult{}, err
	}

	if err := checkEntry(fence, e); err != nil {
		return unitsettings.PutResult{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	sp, err := m.space(s.Unit.Namespace(), fence)
	if err != nil {
		return unitsettings.PutResult{}, err
	}

	if sp.units[s.Unit.UnitID()] != s.Unit.String() {
		return unitsettings.PutResult{}, unitsettings.ErrUnknownUnit
	}

	// The defaults come from the same critical section as the write, as the
	// SQL adapters read them in the transaction of the write.
	levels := sp.levelsOf(s.Unit.Namespace(), sp.collections[sp.members[s.Unit.UnitID()]])

	old, has := sp.records[s.Unit.UnitID()]
	if old.Version != expected {
		return unitsettings.PutResult{}, unitsettings.ErrConflict
	}

	var before *unitsettings.Settings
	if has {
		before = &old
	}

	same, err := sp.checkChange(before, s, &levels)
	if err != nil {
		return unitsettings.PutResult{}, err
	}

	if same {
		result := unitsettings.PutResult{Settings: old, Levels: levels}

		if err := m.finish(ctx, result); err != nil {
			return unitsettings.PutResult{}, err
		}

		return result, nil
	}

	next := *s
	next.Version = expected + 1
	next.UpdatedAt = e.At

	result := unitsettings.PutResult{Settings: next, Levels: levels}

	// The answer is the last step. A lost record changes nothing.
	if err := m.finish(ctx, result); err != nil {
		return unitsettings.PutResult{}, err
	}

	sp.records[s.Unit.UnitID()] = next
	sp.audit = append(sp.audit, unitsettings.ChangeEntry(e, before, &next))

	return result, nil
}

// checkChange checks the approval of next and its apply timing against the stored
// record old, or nil for none. It reports whether next is equal to old.
func (sp *memSpace) checkChange(
	old, next *unitsettings.Settings, levels *unitsettings.Levels,
) (bool, error) {
	if err := sp.approve(old, next); err != nil {
		return false, err
	}

	if old != nil && unitsettings.Equal(old, next) {
		return true, nil
	}

	return false, unitsettings.CheckOverride(old, next, levels)
}

// Delete implements unitsettings.Store.
func (m *memStore) Delete(
	ctx context.Context, unit identity.Object, expected int64, fence namespace.Fence, e audit.Entry,
) error {
	if err := checkEntry(fence, e); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	sp, err := m.space(unit.Namespace(), fence)
	if err != nil {
		return err
	}

	old, ok := sp.records[unit.UnitID()]
	if !ok {
		return unitsettings.ErrNotFound
	}

	if old.Version != expected {
		return unitsettings.ErrConflict
	}

	var gone unitsettings.Settings

	gone.Unit = unit

	if err := m.finish(ctx, gone); err != nil {
		return err
	}

	delete(sp.records, unit.UnitID())
	sp.audit = append(sp.audit, unitsettings.ResetEntry(e, &old))

	return nil
}

// Defaults implements unitsettings.Store.
func (m *memStore) Defaults(_ context.Context, ns namespace.Name) (unitsettings.NamespaceDefaults, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	sp, ok := m.spaces[ns]
	if !ok {
		return emptyDefaults(), namespace.ErrNotFound
	}

	d := sp.defaults
	d.Namespace = ns

	return d, nil
}

// SetDefaults implements unitsettings.Store.
func (m *memStore) SetDefaults(
	ctx context.Context, d unitsettings.NamespaceDefaults, expected int64, fence namespace.Fence, e audit.Entry,
) (unitsettings.NamespaceDefaults, error) {
	if err := d.Validate(); err != nil {
		return emptyDefaults(), err
	}

	if err := checkEntry(fence, e); err != nil {
		return emptyDefaults(), err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	sp, err := m.space(d.Namespace, fence)
	if err != nil {
		return emptyDefaults(), err
	}

	if sp.defaults.Version != expected {
		return emptyDefaults(), unitsettings.ErrConflict
	}

	if unitsettings.SameDefaults(sp.defaults, d) {
		if err := m.finish(ctx, sp.defaults); err != nil {
			return emptyDefaults(), err
		}

		return sp.defaults, nil
	}

	old := sp.defaults
	next := unitsettings.NamespaceDefaults{
		Namespace: d.Namespace,
		Pool:      d.Pool, ApplyTiming: d.ApplyTiming,
		ForbidTimingOverride: d.ForbidTimingOverride,
		Version:              expected + 1,
		UpdatedAt:            e.At,
	}

	if err := m.finish(ctx, next); err != nil {
		return emptyDefaults(), err
	}

	sp.defaults = next
	sp.audit = append(sp.audit, unitsettings.DefaultsEntry(e, old, sp.defaults))

	return sp.defaults, nil
}

// levelsOf returns the levels of ns and of the collection c, the zero object for none.
func (sp *memSpace) levelsOf(ns namespace.Name, c identity.Object) unitsettings.Levels {
	l := unitsettings.Levels{Namespace: sp.defaults, Collection: sp.levels[c.CollectionID()]}
	l.Namespace.Namespace = ns
	l.Collection.Collection = c

	return l
}

// Levels implements unitsettings.Store.
func (m *memStore) Levels(_ context.Context, unit identity.Object) (unitsettings.Levels, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	sp, ok := m.spaces[unit.Namespace()]
	if !ok || sp.units[unit.UnitID()] != unit.String() {
		return unitsettings.Levels{}, unitsettings.ErrUnknownUnit
	}

	return sp.levelsOf(unit.Namespace(), sp.collections[sp.members[unit.UnitID()]]), nil
}

// CollectionLevels implements unitsettings.Store.
func (m *memStore) CollectionLevels(_ context.Context, c identity.Object) (unitsettings.Levels, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	sp, err := m.known(c)
	if err != nil {
		return unitsettings.Levels{}, err
	}

	return sp.levelsOf(c.Namespace(), c), nil
}

// SetCollectionDefaults implements unitsettings.Store.
func (m *memStore) SetCollectionDefaults(
	ctx context.Context, d *unitsettings.CollectionDefaults, expected int64, fence namespace.Fence, e audit.Entry,
) (unitsettings.Levels, error) {
	if err := errors.Join(d.Validate(), checkEntry(fence, e)); err != nil {
		return unitsettings.Levels{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, err := m.space(d.Collection.Namespace(), fence); err != nil {
		return unitsettings.Levels{}, err
	}

	sp, err := m.known(d.Collection)
	if err != nil {
		return unitsettings.Levels{}, err
	}

	levels := sp.levelsOf(d.Collection.Namespace(), d.Collection)
	old := levels.Collection

	if old.Version != expected {
		return unitsettings.Levels{}, unitsettings.ErrConflict
	}

	same := unitsettings.SameCollectionDefaults(&old, d)
	if !same {
		if err := unitsettings.CheckCollectionOverride(&old, d, levels.Namespace); err != nil {
			return unitsettings.Levels{}, err
		}

		levels.Collection = *d
		levels.Collection.Version, levels.Collection.UpdatedAt = expected+1, e.At
	}

	if err := m.finish(ctx, levels); err != nil || same {
		return levels, err
	}

	entry := unitsettings.CollectionDefaultsEntry(e, &old, &levels.Collection)
	entry.ObjectID = d.Collection.CollectionID()
	sp.audit = append(sp.audit, entry)
	sp.levels[d.Collection.CollectionID()] = levels.Collection

	return levels, nil
}

func newMemSpace() *memSpace {
	return &memSpace{
		units:       map[string]string{},
		records:     map[string]unitsettings.Settings{},
		attached:    map[string][]string{},
		defaults:    emptyDefaults(),
		audit:       nil,
		collections: map[string]identity.Object{},
		members:     map[string]string{},
		levels:      map[string]unitsettings.CollectionDefaults{},
		made:        0,
	}
}

// mustSpace returns the space of ns, which the case made before. The caller holds the lock.
func (m *memStore) mustSpace(t *testing.T, ns namespace.Name) *memSpace {
	t.Helper()

	sp, ok := m.spaces[ns]
	if !ok || sp == nil {
		t.Fatalf("the case made no namespace %s", ns)

		return newMemSpace()
	}

	return sp
}

func (m *memStore) makeCollection(t *testing.T, ns, name string) identity.Object {
	t.Helper()

	m.mu.Lock()
	defer m.mu.Unlock()

	sp := m.mustSpace(t, namespace.Name(ns))
	sp.made++

	c := identity.CollectionObject(namespace.Name(ns), name).WithCollectionID("col-" + ns + strconv.Itoa(sp.made))
	sp.collections[name] = c

	return c
}

func (m *memStore) move(t *testing.T, unit, c identity.Object) {
	t.Helper()

	m.mu.Lock()
	defer m.mu.Unlock()

	m.mustSpace(t, unit.Namespace()).members[unit.UnitID()] = c.CollectionName()
}

func (m *memStore) deleteCollection(t *testing.T, c identity.Object) {
	t.Helper()

	m.mu.Lock()
	defer m.mu.Unlock()

	var e audit.Entry

	sp := m.mustSpace(t, c.Namespace())
	old := sp.levels[c.CollectionID()]
	e.Changes = unitsettings.RemovedCollectionDefaults(&old)
	sp.audit = append(sp.audit, e)

	delete(sp.levels, c.CollectionID())
	delete(sp.collections, c.CollectionName())
}

func (m *memStore) harness() unitsettingstest.Harness {
	return unitsettingstest.Harness{
		Records:   m.records,
		Store:     m,
		Namespace: m.makeNamespace,
		Unit:      m.makeUnit,
		Audit:     m.entries,

		Collection: m.makeCollection, Move: m.move, DeleteCollection: m.deleteCollection,
		Attach: m.attach,
	}
}

func (m *memStore) attach(t *testing.T, fence namespace.Fence, obj identity.Object, name string) string {
	t.Helper()

	m.mu.Lock()
	defer m.mu.Unlock()

	sp := m.spaces[fence.Namespace]
	if sp == nil {
		t.Fatalf("no namespace %s", fence.Namespace)
	}

	sp.attached[obj.String()] = append(sp.attached[obj.String()], "pat-"+name)

	return "pat-" + name
}

func (m *memStore) makeNamespace(t *testing.T, name string) namespace.Fence {
	t.Helper()

	ns, err := namespace.ParseName(name)
	if err != nil {
		t.Fatal(err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.spaces[ns]; !ok {
		m.spaces[ns] = newMemSpace()
	}

	return namespace.Fence{Namespace: ns, FailoverVersion: memFence}
}

func (m *memStore) makeUnit(t *testing.T, nsName, tool, name string) identity.Object {
	t.Helper()

	ns, err := namespace.ParseName(nsName)
	if err != nil {
		t.Fatal(err)
	}

	ref, err := identity.UnitObject(tool, ns, name)
	if err != nil {
		t.Fatal(err)
	}

	id := "unit-" + tool + "-" + name

	m.mu.Lock()
	defer m.mu.Unlock()

	sp, ok := m.spaces[ns]
	if !ok {
		t.Fatalf("namespace %s does not exist", nsName)
	}

	sp.units[id] = ref.String()

	return ref.WithUnitID(id)
}

func (m *memStore) entries(t *testing.T, nsName string) []audit.Entry {
	t.Helper()

	ns, err := namespace.ParseName(nsName)
	if err != nil {
		t.Fatal(err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	sp, ok := m.spaces[ns]
	if !ok {
		t.Fatalf("namespace %s does not exist", nsName)
	}

	return append([]audit.Entry(nil), sp.audit...)
}

// finish stores the answer of the request in ctx, when it carries one. It runs
// before the write is applied, so an error leaves the write undone.
func (m *memStore) finish(ctx context.Context, result any) error {
	c, ok := idempotency.CompletionFrom(ctx)
	if !ok {
		return nil
	}

	err := c.Finish(result, func(token string, a idempotency.Answer) error {
		return m.records.Complete(ctx, c.Ref, token, a)
	})
	if err != nil {
		return fmt.Errorf("store the answer: %w", err)
	}

	return nil
}

// space returns the namespace ns after it checked the fence.
func (m *memStore) space(ns namespace.Name, fence namespace.Fence) (*memSpace, error) {
	sp, ok := m.spaces[ns]
	if !ok {
		return nil, namespace.ErrNotFound
	}

	if fence.Namespace != ns || fence.FailoverVersion != memFence {
		return nil, namespace.ErrFenced
	}

	return sp, nil
}

// checkEntry refuses an audit entry that fails validation or that names another
// namespace than the fence.
func checkEntry(fence namespace.Fence, e audit.Entry) error {
	if err := e.Validate(); err != nil {
		return fmt.Errorf("%w: audit entry: %w", unitsettings.ErrInvalid, err)
	}

	if e.Namespace != fence.Namespace {
		return fmt.Errorf("%w: entry names %q: %w", unitsettings.ErrInvalid, e.Namespace, audit.ErrInvalidEntry)
	}

	return nil
}

func zeroSettings() unitsettings.Settings {
	var s unitsettings.Settings

	return s
}

func TestSuiteOverAMemoryStore(t *testing.T) {
	t.Parallel()

	unitsettingstest.Run(t, func(t *testing.T) unitsettingstest.Harness {
		t.Helper()

		return newMemStore().harness()
	})
}

func TestCaseNamesAreUnique(t *testing.T) {
	t.Parallel()

	seen := map[string]bool{}

	for _, name := range unitsettingstest.CaseNames() {
		if seen[name] {
			t.Fatalf("case %q is in the suite twice", name)
		}

		seen[name] = true
	}

	if len(seen) == 0 {
		t.Fatal("the suite has no case")
	}
}

func emptyDefaults() unitsettings.NamespaceDefaults {
	var d unitsettings.NamespaceDefaults

	return d
}

// known returns the space of the live collection c.
func (m *memStore) known(c identity.Object) (*memSpace, error) {
	if !c.IsCollection() || c.CollectionID() == "" {
		return nil, unitsettings.ErrInvalid
	}

	sp, ok := m.spaces[c.Namespace()]
	if !ok || sp.collections[c.CollectionName()].CollectionID() != c.CollectionID() {
		return nil, unitsettings.ErrUnknownCollection
	}

	return sp, nil
}
