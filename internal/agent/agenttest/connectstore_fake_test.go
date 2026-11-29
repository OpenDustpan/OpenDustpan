package agenttest_test

import (
	"context"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/agent/agenttest"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	principalpkg "opendustpan.org/opendustpan/pkg/principal"
)

// TestConnectStoreSuite runs the port suite against the in-memory fake.
func TestConnectStoreSuite(t *testing.T) {
	t.Parallel()

	agenttest.ConnectStoreSuite(t, func(t *testing.T) agenttest.ConnectStoreHarness {
		t.Helper()

		f := agenttest.NewFakeConnectStore()
		r := &fakeConnectReads{fake: f}

		return agenttest.ConnectStoreHarness{
			Connect:    f,
			Records:    r,
			Agents:     r,
			Grants:     r,
			Entries:    r,
			Namespaces: r,
			FailAt: func(t *testing.T, step string) {
				t.Helper()

				if !slices.Contains(agenttest.FakeConnectStoreSteps(), step) {
					t.Fatalf("FailAt(%q): the fake has no such step", step)
				}

				f.SetFailStep(step)
			},
			SeedGrant: func(t *testing.T, g access.Grant, _ audit.Entry) {
				t.Helper()

				if err := f.StoreGrant(g); err != nil {
					t.Fatalf("StoreGrant(%s) = %v, want nil", g.ID, err)
				}
			},
			SeedAgentRecord: func(t *testing.T, principalID string) {
				t.Helper()

				f.StoreAgentRecord(principalID)
			},
		}
	})
}

// fakeConnectReads reads the state of a FakeConnectStore outside the
// connect transaction.
type fakeConnectReads struct {
	fake *agenttest.FakeConnectStore
}

// CreatePrincipal implements agenttest.RecordReader.
func (r *fakeConnectReads) CreatePrincipal(
	_ context.Context, p principalpkg.Principal, _ audit.Entry,
) error {
	return r.fake.StorePrincipal(p)
}

// GetPrincipal implements agenttest.RecordReader.
func (r *fakeConnectReads) GetPrincipal(_ context.Context, id string) (principalpkg.Principal, error) {
	return r.fake.PrincipalByID(id)
}

// GetPrincipalBySubject implements agenttest.RecordReader.
func (r *fakeConnectReads) GetPrincipalBySubject(
	_ context.Context, subject string,
) (principalpkg.Principal, error) {
	return r.fake.PrincipalBySubject(subject)
}

// DisablePrincipal implements agenttest.RecordReader.
func (r *fakeConnectReads) DisablePrincipal(_ context.Context, id string, e audit.Entry) error {
	return r.fake.DisableStoredPrincipal(id, e.At)
}

// GetAgentRecord implements agenttest.AgentReader.
func (r *fakeConnectReads) GetAgentRecord(
	_ context.Context, principalID string,
) (principalpkg.AgentRecord, []principalpkg.AgentSponsor, error) {
	return r.fake.StoredAgentRecord(principalID)
}

// GrantsOf implements agenttest.GrantLister.
func (r *fakeConnectReads) GrantsOf(_ context.Context, subject access.Subject) ([]access.Grant, error) {
	return r.fake.StoredGrants(subject), nil
}

// List implements agenttest.EntryLister.
func (r *fakeConnectReads) List(
	_ context.Context, _ namespace.Name, _ audit.Page,
) (audit.Listing, error) {
	return audit.Listing{Entries: r.fake.StoredEntries(), More: false}, nil
}

// GetNamespace implements agenttest.NamespaceMaker.
func (r *fakeConnectReads) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	return r.fake.NamespaceByName(name)
}

// CreateNamespace implements agenttest.NamespaceMaker.
func (r *fakeConnectReads) CreateNamespace(_ context.Context, ns namespace.Namespace) error {
	return r.fake.StoreNamespace(ns)
}

var (
	_ agenttest.RecordReader   = (*fakeConnectReads)(nil)
	_ agenttest.AgentReader    = (*fakeConnectReads)(nil)
	_ agenttest.GrantLister    = (*fakeConnectReads)(nil)
	_ agenttest.EntryLister    = (*fakeConnectReads)(nil)
	_ agenttest.NamespaceMaker = (*fakeConnectReads)(nil)
)
