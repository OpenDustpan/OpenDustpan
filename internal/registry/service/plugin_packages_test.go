package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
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
func newListEnv(
	t *testing.T,
	authz service.Authorizer,
	states map[namespace.Name]map[string]registry.State,
) packageEnv {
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
	var out strings.Builder
	for i := range page.Packages {
		out.WriteString(page.Packages[i].Namespace.String() + "@" + page.Packages[i].Version + " ")
	}

	return out.String()
}

// wantListEntries fails t unless one entry names each URL of page, and one
// denied entry tells that a namespace was left out.
func (e packageEnv) wantListEntries(t *testing.T, page service.PluginPackagePage) {
	t.Helper()

	issued := map[string]bool{}

	for i := range e.aud.entries {
		if id := changeOf(&e.aud.entries[i], "registry.urlIssuance"); id != "" {
			issued[id] = true
		}
	}

	for i := range page.Packages {
		if p := &page.Packages[i]; !issued[p.URL.IssuanceID] {
			t.Errorf("no entry names the URL of %s", p.Namespace)
		}
	}

	denied := e.aud.serverEntries()
	if len(issued) != 2 || len(denied) != 1 || denied[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("issued = %d, denied = %+v; want 2 issues and one denial", len(issued), denied)
	}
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

	e.wantListEntries(t, page)
	e.wantPages(t)
}

// wantPages reads the list with one package a page.
func (e packageEnv) wantPages(t *testing.T) {
	t.Helper()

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
}

// TestListPluginPackages_FailClosed proves that a list with a port that fails,
// or with no caller, gives out no URL.
func TestListPluginPackages_FailClosed(t *testing.T) {
	t.Parallel()

	states := map[namespace.Name]map[string]registry.State{"acme": published()}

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

	req := service.PluginPackageList{Name: "payments", After: "", Limit: 1}
	if _, err := e.svc.ListPluginPackages(t.Context(), nobody, req); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Errorf("list with no caller = %v, want ErrUnauthenticated", err)
	}

	// A URL that no entry names is not given out.
	e = newListEnv(t, testAuthz{deny: nil}, states)
	e.aud.err = errAuditDown

	if page, err := e.list(t, "", 1); err == nil || len(page.Packages) != 0 {
		t.Errorf("list with no audit store = %+v, %v; want an error", page, err)
	}
}

// TestListPluginPackages_NoRecord proves that a caller that a URL cannot be
// bound to gets an empty page and one denied entry, and that a record that
// cannot be read is an error.
func TestListPluginPackages_NoRecord(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		prepare func(principalStub)
		want    error
		outcome audit.Outcome
	}{
		"no record": {func(s principalStub) { clear(s) }, nil, audit.OutcomeDenied},
		"disabled":  {func(s principalStub) { s.put("prn-alice", fixtureNow()) }, nil, audit.OutcomeDenied},
		"unreadable": {
			func(s principalStub) { s.put(errPrincipalID, time.Time{}) },
			registry.ErrAuthorizeFailed, audit.OutcomeFailure,
		},
	} {
		e := newListEnv(t, testAuthz{deny: nil}, map[namespace.Name]map[string]registry.State{"acme": published()})
		tc.prepare(e.people)

		page, err := e.list(t, "", 1)
		if !errors.Is(err, tc.want) || len(page.Packages) != 0 || page.Next != "" {
			t.Errorf("%s: list = %+v, %v; want no package and %v", name, page, err, tc.want)
		}

		entries := e.aud.serverEntries()
		if len(e.aud.entries) != 0 || len(entries) != 1 || entries[0].Outcome != tc.outcome {
			t.Errorf("%s: entries = %+v, want one with the outcome %s", name, entries, tc.outcome)
		}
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

func TestListPluginPackages_JobToken(t *testing.T) {
	t.Parallel()

	for name, mark := range map[string]func(*identity.Principal){
		"job ID":     func(p *identity.Principal) { p.JobID = "job-1" },
		"credential": func(p *identity.Principal) { p.Credential = identity.CredentialJobToken },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newListEnv(t, testAuthz{deny: nil}, map[namespace.Name]map[string]registry.State{"acme": published()})
			caller := callerOf("alice")
			mark(&caller.Principal)
			page, err := e.svc.ListPluginPackages(
				t.Context(),
				caller,
				service.PluginPackageList{Name: "payments", After: "", Limit: 1},
			)
			if err != nil || len(page.Packages) != 0 || page.Next != "" {
				t.Fatalf("job token got %d packages and error %v", len(page.Packages), err)
			}

			denied := e.aud.serverEntries()
			if len(e.aud.entries) != 0 || len(denied) != 1 || denied[0].Outcome != audit.OutcomeDenied ||
				denied[0].Subject != "alice" {
				t.Fatal("want one denial for alice and no issued URL")
			}
		})
	}
}

// disappearingIssuer removes the principal after the initial check and the first issue.
type disappearingIssuer struct {
	principalStub

	reads int
}

func (s *disappearingIssuer) GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error) {
	s.reads++
	if s.reads == 3 {
		clear(s.principalStub)
	}

	return s.principalStub.GetPrincipalBySubject(ctx, subject)
}

func TestListPluginPackages_PrincipalGoneDuringIssue(t *testing.T) {
	t.Parallel()

	e := newListEnv(
		t,
		testAuthz{deny: nil},
		map[namespace.Name]map[string]registry.State{"acme": published(), "beta": published()},
	)
	e.svc = packageServiceWith(
		t,
		e,
		func(cfg *service.Config) { cfg.Principals = &disappearingIssuer{principalStub: e.people, reads: 0} },
	)

	page, err := e.list(t, "", 2)
	if err != nil || len(page.Packages) != 0 || page.Next != "" {
		t.Fatalf("got %d packages and error %v, want an empty page", len(page.Packages), err)
	}

	entries := e.aud.entries
	if len(entries) != 2 || entries[0].Outcome != audit.OutcomeSuccess || entries[1].Outcome != audit.OutcomeDenied ||
		changeOf(&entries[0], "registry.urlIssuance") == "" {
		t.Fatal("want a record of the first URL and a denial of the second")
	}
}

type failedListRead struct {
	*memStore

	scan bool
}

func (f failedListRead) PluginNamespaces(
	ctx context.Context,
	name string,
	after namespace.Name,
	limit int,
) ([]namespace.Name, error) {
	if f.scan {
		return nil, errStoreHost
	}

	return f.memStore.PluginNamespaces(ctx, name, after, limit)
}

func (f failedListRead) List(ctx context.Context, addr registry.Address) ([]registry.Release, error) {
	if addr.Namespace == "beta" {
		return nil, errStoreHost
	}

	return f.memStore.List(ctx, addr)
}

func TestListPluginPackages_StoreFailure(t *testing.T) {
	t.Parallel()

	for _, port := range []string{"scan", "namespace", "release"} {
		t.Run(port, func(t *testing.T) {
			t.Parallel()

			e := newListEnv(
				t,
				testAuthz{deny: nil},
				map[namespace.Name]map[string]registry.State{"acme": published(), "beta": published()},
			)
			e.svc = packageServiceWith(t, e, func(cfg *service.Config) {
				if port == "namespace" {
					cfg.Namespaces = failingNamespaces{err: errStoreHost}
				} else {
					cfg.Store = failedListRead{memStore: e.store, scan: port == "scan"}
				}
			})
			page, err := e.list(t, "", 2)
			if err == nil || errors.Is(err, errStoreHost) || strings.Contains(err.Error(), "pg-7") ||
				len(page.Packages) != 0 ||
				page.Next != "" {
				t.Fatalf("got %d packages and error %v, want no package and a fixed error", len(page.Packages), err)
			}

			entries := e.aud.serverEntries()
			if len(e.aud.entries) != 0 || len(entries) != 1 || entries[0].Outcome != audit.OutcomeFailure ||
				entries[0].Reason != "store-read-failed" {
				t.Fatal("want one failed store read and no issued URL")
			}
		})
	}
}
