package agenttest_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	agentpkg "opendustpan.org/opendustpan/internal/agent"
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

// TestCheckSponsorCountGuard reaches the sponsor count guard of the fake
// directly, past NewConnectWrite, which refuses the same counts first.
func TestCheckSponsorCountGuard(t *testing.T) {
	t.Parallel()

	t.Run("no sponsor", func(t *testing.T) {
		t.Parallel()

		f, _ := newSponsorStore(t, 0)

		assertSponsorRefusal(t, f.CheckSponsors(nil), "want 1 to 5")
	})

	t.Run("one to five sponsors", func(t *testing.T) {
		t.Parallel()

		f, ids := newSponsorStore(t, 5)

		for n := 1; n <= 5; n++ {
			if err := f.CheckSponsors(ids[:n]); err != nil {
				t.Fatalf("CheckSponsors of %d sponsors = %v, want nil", n, err)
			}
		}
	})

	t.Run("six sponsors", func(t *testing.T) {
		t.Parallel()

		f, ids := newSponsorStore(t, 6)

		assertSponsorRefusal(t, f.CheckSponsors(ids), "want 1 to 5")
	})
}

// TestCheckSponsorRepeatGuard reaches the repeated-sponsor guard of the fake
// directly, past NewConnectWrite, which refuses the same write first.
func TestCheckSponsorRepeatGuard(t *testing.T) {
	t.Parallel()

	f, ids := newSponsorStore(t, 1)

	assertSponsorRefusal(t, f.CheckSponsors([]string{ids[0], ids[0]}), "is repeated")
}

// TestCheckSponsorStoredGuard reaches the not-stored sponsor guard of the
// fake directly, past NewConnectWrite.
func TestCheckSponsorStoredGuard(t *testing.T) {
	t.Parallel()

	f, ids := newSponsorStore(t, 1)

	assertSponsorRefusal(t, f.CheckSponsors([]string{ids[0], "prn-sponsor-missing"}), "is not stored")
}

// newSponsorStore returns a fake with n stored persons and their IDs.
func newSponsorStore(t *testing.T, n int) (*agenttest.FakeConnectStore, []string) {
	t.Helper()

	f := agenttest.NewFakeConnectStore()

	ids := make([]string, 0, n)
	for i := range n {
		id := fmt.Sprintf("prn-sponsor-%d", i)
		p := principalpkg.Principal{
			CreatedAt: time.Time{}, UpdatedAt: time.Time{}, DisabledAt: time.Time{},
			ID: id, Subject: fmt.Sprintf("sponsor-%d@example.com", i), DisplayName: "",
			Kind: principalpkg.KindPerson, Source: principalpkg.SourceLocal,
			Namespace: "", GroupCount: 0, BreakGlass: false,
		}

		if err := f.StorePrincipal(p); err != nil {
			t.Fatalf("store sponsor %s: %v", id, err)
		}

		ids = append(ids, id)
	}

	return f, ids
}

// assertSponsorRefusal fails unless err names ErrConnectSponsorInvalid with
// want.
func assertSponsorRefusal(t *testing.T, err error, want string) {
	t.Helper()

	if err == nil || !errors.Is(err, agentpkg.ErrConnectSponsorInvalid) || !strings.Contains(err.Error(), want) {
		t.Fatalf("CheckSponsors = %v, want ErrConnectSponsorInvalid with %q", err, want)
	}
}
