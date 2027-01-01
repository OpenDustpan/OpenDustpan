package unitsettingssvc_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/unitsettingssvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// memStore is a unitsettings.Store in memory for one namespace. It keeps the
// entries it was given, so a test sees what the service stamped on them.
type memStore struct {
	mu       sync.Mutex
	records  map[string]unitsettings.Settings
	defaults unitsettings.NamespaceDefaults
	// collection is the level of the one collection, which holds every unit.
	collection unitsettings.CollectionDefaults
	entries    []audit.Entry
	fences     []namespace.Fence
	// defaultsAtPut, when set, replaces the defaults at the start of every
	// Put, as another writer that commits between the read of the service and
	// the write. The write then returns the new defaults.
	defaultsAtPut *unitsettings.NamespaceDefaults
}

func newMemStore() *memStore {
	return &memStore{
		mu:         sync.Mutex{},
		records:    map[string]unitsettings.Settings{},
		collection: noCollection(),
		defaults: unitsettings.NamespaceDefaults{
			Namespace:            "",
			Pool:                 "",
			ApplyTiming:          "",
			ForbidTimingOverride: false,
			Version:              0,
			UpdatedAt:            time.Time{},
		},
		entries:       nil,
		fences:        nil,
		defaultsAtPut: nil,
	}
}

func (m *memStore) Get(_ context.Context, unit identity.Object) (unitsettings.Settings, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	s, ok := m.records[unit.UnitID()]
	if !ok {
		return unitsettings.Settings{}, unitsettings.ErrNotFound
	}

	return s, nil
}

func (m *memStore) Put(
	_ context.Context, s *unitsettings.Settings, expected int64, fence namespace.Fence, e audit.Entry,
) (unitsettings.PutResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.defaultsAtPut != nil {
		m.defaults = *m.defaultsAtPut
	}

	old := m.records[s.Unit.UnitID()]
	if old.Version != expected {
		return unitsettings.PutResult{}, unitsettings.ErrConflict
	}

	next := *s
	next.Version = expected + 1
	next.UpdatedAt = e.At
	m.records[s.Unit.UnitID()] = next
	m.entries = append(m.entries, e)
	m.fences = append(m.fences, fence)

	defaults := m.defaults
	defaults.Namespace = s.Unit.Namespace()

	return unitsettings.PutResult{Settings: next, Levels: m.levelsWith(defaults)}, nil
}

func (m *memStore) Delete(
	_ context.Context, unit identity.Object, expected int64, fence namespace.Fence, e audit.Entry,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	old, ok := m.records[unit.UnitID()]
	if !ok {
		return unitsettings.ErrNotFound
	}

	if old.Version != expected {
		return unitsettings.ErrConflict
	}

	delete(m.records, unit.UnitID())
	m.entries = append(m.entries, e)
	m.fences = append(m.fences, fence)

	return nil
}

func (m *memStore) Defaults(context.Context, namespace.Name) (unitsettings.NamespaceDefaults, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.defaults, nil
}

func (m *memStore) SetDefaults(
	_ context.Context, d unitsettings.NamespaceDefaults, expected int64, fence namespace.Fence, e audit.Entry,
) (unitsettings.NamespaceDefaults, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.defaults.Version != expected {
		return unitsettings.NamespaceDefaults{}, unitsettings.ErrConflict
	}

	d.Version = expected + 1
	d.UpdatedAt = e.At
	m.defaults = d
	m.entries = append(m.entries, e)
	m.fences = append(m.fences, fence)

	return d, nil
}

// fixedFences gives the fence of version 7.
type fixedFences struct{}

func (fixedFences) Fence(_ context.Context, ns namespace.Name) (namespace.Fence, error) {
	return namespace.Fence{Namespace: ns, FailoverVersion: 7}, nil
}

// profileOne and profileTwo are profile IDs. The rig has profileOne only.
const (
	profileOne = "prf-0000000000000000000000000000000a"
	profileTwo = "prf-0000000000000000000000000000000b"
)

// blockPlan is a profile with commands and a time limit for the plan only.
const blockPlan = "schemaVersion: 1\nvalues: { region: a }\nexecution:\n  commands:\n    plan:\n" +
	"      - { name: a, role: tool, phase: plan, args: [tofu, plan] }\n  timeouts: { plan: 1h }\n"

// memRevisions is the revisions of the profiles in memory. reads has the profile of each
// read, and err, when set, is the answer of each read.
type memRevisions struct {
	mu        sync.Mutex
	documents map[string][]profile.Revision
	reads     []string
	err       error
}

func newMemRevisions() *memRevisions {
	m := &memRevisions{mu: sync.Mutex{}, documents: map[string][]profile.Revision{}, reads: nil, err: nil}
	m.save(profileOne, blockPlan)

	return m
}

func (m *memRevisions) Revision(
	_ context.Context, ns namespace.Name, id profile.ID, at profile.At,
) (profile.Revision, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.reads = append(m.reads, string(id))

	if m.err != nil {
		return profile.Revision{}, m.err
	}

	all := m.documents[string(id)]

	number := at.Number
	if number == 0 {
		number = len(all)
	}

	if ns != "acme" || number < 1 || number > len(all) {
		return profile.Revision{}, profile.ErrNotFound
	}

	return all[number-1], nil
}

// save adds a revision with the document doc.
func (m *memRevisions) save(id, doc string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.documents[id] = append(m.documents[id], profile.Revision{
		Profile: profile.ID(id), Number: len(m.documents[id]) + 1, Document: []byte(doc), SHA256: "", Author: "ada",
		CreatedAt: time.Unix(0, 0), Reason: "", Reads: nil, Units: nil, Retracted: nil,
	})
}

// remove deletes the profile id.
func (m *memRevisions) remove(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.documents, id)
}

// retract retracts the newest revision of id.
func (m *memRevisions) retract(t *testing.T, id string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()

	all := m.documents[id]
	if len(all) == 0 {
		t.Fatalf("cannot retract profile %s without a revision", id)
	}
	all[len(all)-1].Retracted = &profile.Retraction{Replacement: 0, By: "ada", At: time.Unix(1, 0), Reason: "leak"}
}

// grants allows each action but the ones in denied, and records each check.
type grants struct {
	mu     sync.Mutex
	denied map[identity.Action]bool
	err    error
	checks []string
}

func (g *grants) Authorize(_ context.Context, p identity.Principal, a identity.Action, o identity.Object) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.checks = append(g.checks, p.Subject+" "+string(a)+" "+o.String())

	if g.err != nil {
		return g.err
	}

	if g.denied[a] {
		return identity.ErrDenied
	}

	return nil
}

func (*grants) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}, nil
}

// byAda is a write of ada.
func byAda() *unitsettingssvc.Actor {
	var p identity.Principal

	p.Subject = "ada"

	return &unitsettingssvc.Actor{Principal: p, Entry: entry()}
}

// memConnections holds the connections of acme.
type memConnections struct{ records []forge.ConnectionRecord }

func (m memConnections) GetConnection(
	_ context.Context, ns namespace.Name, id string,
) (forge.ConnectionRecord, error) {
	for i := range m.records {
		if m.records[i].Namespace == ns && m.records[i].ID == id {
			return m.records[i], nil
		}
	}

	return forge.ConnectionRecord{}, forge.ErrConnectionNotFound
}

func (m memConnections) ListConnections(_ context.Context, ns namespace.Name) ([]forge.ConnectionRecord, error) {
	var out []forge.ConnectionRecord

	for i := range m.records {
		if m.records[i].Namespace == ns {
			out = append(out, m.records[i])
		}
	}

	return out, nil
}

// memPools holds runner pools.
type memPools struct{ pools []runner.Pool }

func (m memPools) Pool(_ context.Context, id string) (runner.Pool, error) {
	for i := range m.pools {
		if m.pools[i].ID == id {
			return m.pools[i], nil
		}
	}

	return runner.Pool{}, runner.ErrNotFound
}

func (m memPools) Pools(_ context.Context, ns namespace.Name) ([]runner.Pool, error) {
	var out []runner.Pool

	for i := range m.pools {
		if m.pools[i].Namespace == ns {
			out = append(out, m.pools[i])
		}
	}

	return out, nil
}

func fixedNow() time.Time { return time.Unix(1_800_000_000, 0) }

// connection is a connection of the namespace ns.
func connection(ns namespace.Name, id string, push, isDefault bool) forge.ConnectionRecord {
	return forge.ConnectionRecord{
		CreatedAt: time.Unix(0, 0), UpdatedAt: time.Unix(0, 0), Namespace: ns, ID: id, Kind: forge.KindGitHub,
		Auth: forge.AuthApp, Scope: forge.AppScopeInstallation, InstallationID: "1", Version: 1, Push: push,
		Default: isDefault,
	}
}

// pool is a runner pool of the namespace ns.
func pool(id string, ns namespace.Name, purpose runner.Purpose) runner.Pool {
	return runner.Pool{
		PodCheck: "",
		ID:       id, Namespace: ns, Name: "ci", Purpose: purpose, Lease: 0, Concurrency: 0, Isolation: nil,
		GitCredentials: runner.GitCredentials{Mode: "", Helper: ""}, CreatedAt: time.Unix(0, 0),
		UpdatedAt: time.Unix(0, 0),
	}
}

// settingsFor is the empty record of unit: no field is set.
func settingsFor(unit identity.Object) unitsettings.Settings {
	return unitsettings.Settings{
		Execution:    unitsettings.Execution{Source: "", Profile: ""},
		Unit:         unit,
		Executor:     "",
		Pool:         "",
		CodeLocation: unitsettings.CodeLocation{Connection: "", Repository: "", Ref: "", Directory: ""},
		WriteBack:    unitsettings.WriteBack{Delivery: "", Files: nil},
		ReviewRequests: unitsettings.ReviewRequests{
			Enabled: false,
		},
		ApplyTiming: "",
		Steps:       nil,
		Version:     0,
		UpdatedAt:   time.Time{},
		Approved:    unitsettings.ApprovedLocation{Connection: "", Repository: ""}, Approval: nil,
	}
}

// noCollection is the collection level that nobody set.
func noCollection() unitsettings.CollectionDefaults {
	return unitsettings.CollectionDefaults{
		Collection:  identity.CollectionObject("acme", "payments").WithCollectionID("col-1"),
		ApplyTiming: "", ForbidTimingOverride: false, Version: 0, UpdatedAt: time.Time{},
	}
}

func (m *memStore) Levels(_ context.Context, unit identity.Object) (unitsettings.Levels, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	d := m.defaults
	d.Namespace = unit.Namespace()

	return m.levelsWith(d), nil
}

func (m *memStore) CollectionLevels(ctx context.Context, c identity.Object) (unitsettings.Levels, error) {
	if c.CollectionID() != "col-1" {
		return unitsettings.Levels{}, unitsettings.ErrUnknownCollection
	}

	return m.Levels(ctx, c)
}

func (m *memStore) SetCollectionDefaults(
	_ context.Context, d *unitsettings.CollectionDefaults, expected int64, fence namespace.Fence, e audit.Entry,
) (unitsettings.Levels, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.collection.Version != expected {
		return unitsettings.Levels{}, unitsettings.ErrConflict
	}

	if err := unitsettings.CheckCollectionOverride(&m.collection, d, m.defaults); err != nil {
		return unitsettings.Levels{}, err
	}

	next := *d
	next.Version, next.UpdatedAt = expected+1, e.At

	m.collection = next
	m.entries = append(m.entries, e)
	m.fences = append(m.fences, fence)

	return m.levelsWith(m.defaults), nil
}

func (m *memStore) levelsWith(d unitsettings.NamespaceDefaults) unitsettings.Levels {
	return unitsettings.Levels{Namespace: d, Collection: m.collection}
}
