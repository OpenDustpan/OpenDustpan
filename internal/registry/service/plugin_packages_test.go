package service_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// namespaceAuthz refuses the read of each namespace in deny. It answers err,
// when set, for every other one.
type namespaceAuthz struct {
	deny map[namespace.Name]bool
	err  error
}

func (a namespaceAuthz) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if a.deny[obj.Namespace()] {
		return &identity.DeniedError{Subject: p.Subject, Action: action, Object: obj}
	}

	return a.err
}

// newListEnv returns a service whose namespaces each hold the plugin payments
// with the versions of states.
func newListEnv(t *testing.T, authz service.Authorizer, states map[namespace.Name]map[string]registry.State) packageEnv {
	t.Helper()

	signer, err := pluginurl.NewSigner(sessionkeytest.NewRingHarness(t).Ring.PurposeKeys(), fixtureNow)
	if err != nil {
		t.Fatal(err)
	}

	e := newPackageEnvWith(t, signer, authz, nil)
	clear(e.ns)

	n := 0

	for ns, versions := range states {
		e.ns[ns] = namespaceOf(ns, namespace.ID(fmt.Sprintf("ns-abcdefghij%010d", n)), fixtureNow())
		n++

		addr := registry.Address{Namespace: ns, Kind: registry.KindPlugin, Name: "payments", System: ""}

		for v, st := range versions {
			rel := e.store.releases[relKey(addr, v)]
			rel.Address, rel.Version, rel.State, rel.PublishedAt = addr, v, st, fixtureNow()
			e.store.releases[relKey(addr, v)] = rel
		}
	}

	return e
}

func published() map[string]registry.State {
	return map[string]registry.State{"1.0.0": registry.Published}
}

func (e packageEnv) list(t *testing.T, after namespace.Name, limit int) (service.PluginPackagePage, error) {
	t.Helper()

	return e.svc.ListPluginPackages(t.Context(), callerOf("alice"), service.PluginPackageList{
		Name: "payments", After: after, Limit: limit,
	})
}

func namespacesOf(page service.PluginPackagePage) string {
	out := ""
	for _, p := range page.Packages {
		out += p.Namespace.String() + "@" + p.Version + " "
	}

	return out
}

// TestListPluginPackages_ReadableOnly proves that a list holds the readable
// namespaces with a version that latest selects, in order, and that neither the
// page nor its token tells of a namespace that was left out.
func TestListPluginPackages_ReadableOnly(t *testing.T) {
	t.Parallel()

	e := newListEnv(t, namespaceAuthz{deny: map[namespace.Name]bool{"secret": true}, err: nil},
		map[namespace.Name]map[string]registry.State{
			"beta":    {"1.0.0": registry.Published, "2.0.0": registry.Deprecated, "3.0.0": registry.Retracted},
			"acme":    published(),
			"revoked": {"1.0.0": registry.Revoked},
			"secret":  published(),
		})

	page, err := e.list(t, "", service.MaxPluginPackages)
	if err != nil || namespacesOf(page) != "acme@1.0.0 beta@2.0.0 " || page.Next != "" {
		t.Fatalf("list = %s next %q, %v", namespacesOf(page), page.Next, err)
	}

	issued := map[string]bool{}

	for i := range e.aud.entries {
		if id := changeOf(&e.aud.entries[i], "registry.urlIssuance"); id != "" {
			issued[id] = true
		}
	}

	for _, p := range page.Packages {
		if !issued[p.URL.IssuanceID] {
			t.Errorf("no entry names the URL of %s", p.Namespace)
		}
	}

	denied := e.aud.serverEntries()
	if len(issued) != 2 || len(denied) != 1 || denied[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("issued = %d, denied = %+v; want 2 issues and one denial", len(issued), denied)
	}

	first, err := e.list(t, "", 1)
	if err != nil || namespacesOf(first) != "acme@1.0.0 " || first.Next != "acme" {
		t.Fatalf("first page = %s next %q, %v", namespacesOf(first), first.Next, err)
	}

	// The next namespaces hold no version or are not readable: no token.
	last, err := e.list(t, first.Next, 1)
	if err != nil || namespacesOf(last) != "beta@2.0.0 " || last.Next != "" {
		t.Fatalf("last page = %s next %q, %v; want no next page", namespacesOf(last), last.Next, err)
	}
}

// TestListPluginPackages_ScansEachPage proves that a readable namespace after
// more unreadable ones than one read holds is in the list.
func TestListPluginPackages_ScansEachPage(t *testing.T) {
	t.Parallel()

	deny := map[namespace.Name]bool{}
	states := map[namespace.Name]map[string]registry.State{"zeta": published()}

	for i := range 250 {
		ns := namespace.Name(fmt.Sprintf("hidden-%03d", i))
		deny[ns], states[ns] = true, published()
	}

	page, err := newListEnv(t, namespaceAuthz{deny: deny, err: nil}, states).list(t, "", 1)
	if err != nil || namespacesOf(page) != "zeta@1.0.0 " || page.Next != "" {
		t.Fatalf("list = %s next %q, %v", namespacesOf(page), page.Next, err)
	}
}

func TestListPluginPackages_Refusals(t *testing.T) {
	t.Parallel()

	states := map[namespace.Name]map[string]registry.State{"acme": published()}

	for name, req := range map[string]service.PluginPackageList{
		"no name":            {Name: "", After: "", Limit: 1},
		"a name with a path": {Name: "../payments", After: "", Limit: 1},
		"a hostile token":    {Name: "payments", After: "../acme", Limit: 1},
		"no limit":           {Name: "payments", After: "", Limit: 0},
		"a large limit":      {Name: "payments", After: "", Limit: service.MaxPluginPackages + 1},
	} {
		e := newListEnv(t, testAuthz{deny: nil}, states)

		page, err := e.svc.ListPluginPackages(t.Context(), callerOf("alice"), req)
		if !errors.Is(err, registry.ErrInvalid) || len(page.Packages) != 0 || len(e.aud.serverEntries()) != 1 {
			t.Errorf("%s = %+v, %v with %d denied entries; want ErrInvalid and one", name, page, err,
				len(e.aud.serverEntries()))
		}
	}

	e := newListEnv(t, namespaceAuthz{deny: nil, err: errGrantsDown}, states)
	if page, err := e.list(t, "", 1); !errors.Is(err, registry.ErrAuthorizeFailed) || errors.Is(err, errGrantsDown) ||
		len(page.Packages) != 0 || len(e.aud.serverEntries()) != 1 {
		t.Errorf("list with a failed authorizer = %+v, %v; want ErrAuthorizeFailed and one entry", page, err)
	}

	none := newPackageEnvWith(t, nil, testAuthz{deny: nil}, published())
	if _, err := none.list(t, "", 1); !errors.Is(err, service.ErrNoSigner) || len(none.aud.serverEntries()) != 1 {
		t.Errorf("list with no signer = %v, want ErrNoSigner and one entry", err)
	}

	var nobody *service.Caller
	if _, err := e.svc.ListPluginPackages(t.Context(), nobody, service.PluginPackageList{
		Name: "payments", After: "", Limit: 1,
	}); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Errorf("list with no caller = %v, want ErrUnauthenticated", err)
	}

	// A URL that no entry names is not given out.
	e = newListEnv(t, testAuthz{deny: nil}, states)
	e.aud.err = errAuditDown

	if page, err := e.list(t, "", 1); err == nil || len(page.Packages) != 0 {
		t.Errorf("list with no audit store = %+v, %v; want an error", page, err)
	}
}

// TestListPluginPackages_AnotherAddress proves that a list signs no URL for a
// release at another address than the one it asked for.
func TestListPluginPackages_AnotherAddress(t *testing.T) {
	t.Parallel()

	e := newListEnv(t, testAuthz{deny: nil}, map[namespace.Name]map[string]registry.State{"acme": published()})
	e.svc = serviceOverOtherAddresses(t, e)

	if page, err := e.list(t, "", 1); err != nil || len(page.Packages) != 0 || len(e.aud.entries) != 0 {
		t.Fatalf("list = %+v, %v; want no package and no issue", page, err)
	}
}
