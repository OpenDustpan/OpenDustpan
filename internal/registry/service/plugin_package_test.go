package service_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/audit"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/registry"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// packageEnv is a service with a signer over a store that holds the plugin
// releases of a test.
type packageEnv struct {
	svc   *service.Service
	store *memStore
	aud   *memAudit
	ns    nsStub
	// people holds the principal records. An empty stub means no record.
	people principalStub
}

const packageNS = namespace.ID("ns-abcdefghij0123456789")

// newPackageEnv returns a service with a signer over the releases states.
func newPackageEnv(t *testing.T, states map[string]registry.State) packageEnv {
	t.Helper()

	signer, err := pluginurl.NewSigner(sessionkeytest.NewRingHarness(t).Ring.PurposeKeys(), fixtureNow)
	if err != nil {
		t.Fatal(err)
	}

	return newPackageEnvWith(t, signer, testAuthz{deny: nil}, states)
}

// newPackageEnvWith returns a service with signer, which may be nil, and
// authz over the releases states.
func newPackageEnvWith(
	t *testing.T, signer *pluginurl.Signer, authz service.Authorizer, states map[string]registry.State,
) packageEnv {
	t.Helper()

	return newPackageEnvOf(t, packageParts{signer: signer, authz: authz, grants: nil, temp: nil, holders: nil}, states)
}

// packageParts are the ports that a test of the plugin packages replaces.
type packageParts struct {
	signer *pluginurl.Signer
	authz  service.Authorizer
	grants service.GrantNamer
	temp   service.TempAdminReader
	// holders tells who holds a grant in a namespace.
	holders service.GrantHolders
}

// newPackageEnvTemp returns a service over the temporary administrators temp.
func newPackageEnvTemp(t *testing.T, temp service.TempAdminReader) packageEnv {
	t.Helper()

	signer, err := pluginurl.NewSigner(sessionkeytest.NewRingHarness(t).Ring.PurposeKeys(), fixtureNow)
	if err != nil {
		t.Fatal(err)
	}

	return newPackageEnvOf(t, packageParts{
		signer: signer, authz: testAuthz{deny: nil}, grants: nil, temp: temp, holders: nil,
	}, map[string]registry.State{"1.0.0": registry.Published})
}

// newPackageEnvOf returns a service with parts over the releases states.
func newPackageEnvOf(t *testing.T, parts packageParts, states map[string]registry.State) packageEnv {
	t.Helper()

	dir, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { closeQuietly(dir) })

	store := newMemStore()
	addr := registry.Address{Namespace: "acme", Kind: registry.KindPlugin, Name: "payments", System: ""}

	for v, st := range states {
		rel := store.releases[relKey(addr, v)]
		rel.Address, rel.Version, rel.State, rel.PublishedAt = addr, v, st, fixtureNow()
		store.releases[relKey(addr, v)] = rel
	}

	aud := newMemAudit()
	ns := nsStub{"acme": namespaceOf("acme", packageNS, fixtureNow())}
	cfg := configAudit(store, dir, ns, fixtureNow(),
		auditSinks{aud: aud, logger: slog.New(slog.DiscardHandler), onFail: func() {}})

	cfg.PluginURLs = parts.signer
	cfg.Authorizer = parts.authz
	cfg.GrantNames = parts.grants
	cfg.TempAdmins = parts.temp
	cfg.Grants = parts.holders
	people := principalStub{}
	people.put("prn-alice", time.Time{})
	cfg.Principals = people

	svc, err := service.New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	return packageEnv{svc: svc, store: store, aud: aud, ns: ns, people: people}
}

func (e packageEnv) resolve(t *testing.T, version string) (service.PluginPackage, error) {
	t.Helper()

	return e.svc.ResolvePluginPackage(t.Context(), callerOf("alice"), service.PluginPackageRequest{
		Namespace: "acme", Name: "payments", Version: version,
	})
}

func TestResolvePluginPackage_LifeCycle(t *testing.T) {
	t.Parallel()

	e := newPackageEnv(t, map[string]registry.State{
		"1.0.0": registry.Published, "1.1.0": registry.Deprecated, "1.2.0": registry.Retracted,
		"1.3.0": registry.Revoked,
	})

	for _, tc := range []struct {
		version string
		want    string
	}{
		{service.LatestVersion, "1.1.0"},
		{"1.0.0", "1.0.0"},
		{"1.1.0", "1.1.0"},
		{"1.2.0", "1.2.0"},
		{"1.3.0", ""},
		{"9.9.9", ""},
	} {
		got, err := e.resolve(t, tc.version)
		if tc.want == "" {
			if !errors.Is(err, registry.ErrNotFound) {
				t.Errorf("%s: %v, want ErrNotFound", tc.version, err)
			}

			continue
		}

		if err != nil || got.Version != tc.want || !strings.HasPrefix(got.URL.Token, "pu1.") ||
			!got.URL.ExpiresAt.Equal(fixtureNow().Add(pluginurl.Validity)) {
			t.Errorf("%s: %+v %v, want %s", tc.version, got, err, tc.want)
		}
	}
}

func TestResolvePluginPackage_IssueAudited(t *testing.T) {
	t.Parallel()

	e := newPackageEnv(t, map[string]registry.State{"1.0.0": registry.Published})

	got, err := e.resolve(t, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}

	e.aud.mu.Lock()
	entries := append([]audit.Entry(nil), e.aud.entries...)
	e.aud.mu.Unlock()

	var issued *audit.Entry

	for i := range entries {
		if entries[i].Reason == "plugin download URL issued" {
			issued = &entries[i]
		}
	}

	if issued == nil || issued.Subject != "alice" || issued.Outcome != audit.OutcomeSuccess {
		t.Fatalf("entries = %+v, want one issue entry", entries)
	}

	requireIssueChanges(t, issued.Changes, got.URL)

	// A failed audit append gives no URL.
	f := newPackageEnv(t, map[string]registry.State{"1.0.0": registry.Published})
	f.aud.err = errAuditDown

	if _, err := f.resolve(t, "1.0.0"); err == nil {
		t.Fatal("a URL with no audit entry was given out")
	}
}

// requireIssueChanges checks that changes name the issuance ID, the key ID
// and the expiry of u, and hold no part of the token.
func requireIssueChanges(t *testing.T, changes []audit.Change, u pluginurl.URL) {
	t.Helper()

	byKey := map[string]string{}
	for _, c := range changes {
		byKey[c.Key] = c.New

		if len(c.New) > 40 && strings.Contains(u.Token, c.New) {
			t.Fatal("the entry holds the token")
		}
	}

	if byKey["registry.urlIssuance"] != u.IssuanceID || byKey["registry.urlKeyId"] != u.KeyID ||
		byKey["registry.urlExpiresAt"] != u.ExpiresAt.UTC().Format(time.RFC3339) {
		t.Fatalf("changes = %v", byKey)
	}
}

// fakeGrantNames names ids, or fails with err. It records the last question.
type fakeGrantNames struct {
	ids []string
	err error

	action identity.Action
	object identity.Object
}

func grantsNamed(ids ...string) *fakeGrantNames {
	return &fakeGrantNames{ids: ids, err: nil, action: "", object: identity.ServerObject()}
}

func (g *fakeGrantNames) GrantIDsFor(
	_ context.Context, _ identity.Principal, action identity.Action, obj identity.Object,
) ([]string, error) {
	g.action, g.object = action, obj

	return g.ids, g.err
}

// changeOf returns the new value of the change key of e.
func changeOf(e *audit.Entry, key string) string {
	for _, c := range e.Changes {
		if c.Key == key {
			return c.New
		}
	}

	return ""
}

// TestResolvePluginPackage_GrantsAudited proves that the issue entry says why
// the principal may read: the grants that give the read action, the
// administrator, or no stored grant.
func TestResolvePluginPackage_GrantsAudited(t *testing.T) {
	t.Parallel()

	req := service.PluginPackageRequest{Namespace: "acme", Name: "payments", Version: "1.0.0"}

	for name, tc := range map[string]struct {
		grants *fakeGrantNames
		admin  bool
		want   string
	}{
		"two grants":       {grantsNamed("grt-a", "grt-b"), false, "grt-a,grt-b"},
		"an administrator": {grantsNamed(), true, "administrator"},
		"no stored grant":  {grantsNamed(), false, "none"},
		"no grant store":   {nil, false, "none"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPackageEnvGrants(t, tc.grants)
			c := callerOf("alice")
			c.Principal.Admin = tc.admin

			if _, err := e.svc.ResolvePluginPackage(t.Context(), c, req); err != nil {
				t.Fatal(err)
			}

			if got := changeOf(&e.aud.entries[len(e.aud.entries)-1], "registry.readGrants"); got != tc.want {
				t.Fatalf("grants of the entry = %q, want %q", got, tc.want)
			}

			if tc.grants != nil && !tc.admin && (tc.grants.action != identity.ActionRegistryRead ||
				tc.grants.object != identity.NamespaceObject("acme")) {
				t.Fatalf("asked for the grants of %s on %s", tc.grants.action, tc.grants.object)
			}
		})
	}
}

// TestResolvePluginPackage_GrantsUnreadable proves that no URL goes out when
// the grants cannot be read, and that a failure entry records it.
func TestResolvePluginPackage_GrantsUnreadable(t *testing.T) {
	t.Parallel()

	failing := grantsNamed()
	failing.err = errGrantsDown

	e := newPackageEnvGrants(t, failing)

	got, err := e.resolve(t, "1.0.0")
	if !errors.Is(err, registry.ErrAuthorizeFailed) || errors.Is(err, errGrantsDown) || got.URL.Token != "" {
		t.Fatalf("resolve with no readable grants = %+v, %v; want ErrAuthorizeFailed with no cause", got, err)
	}

	last := e.aud.entries[len(e.aud.entries)-1]
	if last.Outcome != audit.OutcomeFailure || last.Reason != "the grants of the principal cannot be read" {
		t.Fatalf("last entry = %+v, want the failure", last)
	}
}

// newPackageEnvGrants returns a service with a signer and the grant port
// grants, which may be nil, over one published version.
func newPackageEnvGrants(t *testing.T, grants *fakeGrantNames) packageEnv {
	t.Helper()

	signer, err := pluginurl.NewSigner(sessionkeytest.NewRingHarness(t).Ring.PurposeKeys(), fixtureNow)
	if err != nil {
		t.Fatal(err)
	}

	var namer service.GrantNamer
	if grants != nil {
		namer = grants
	}

	return newPackageEnvOf(t, packageParts{
		signer: signer, authz: testAuthz{deny: nil}, grants: namer, temp: nil, holders: nil,
	}, map[string]registry.State{"1.0.0": registry.Published})
}

func TestResolvePluginPackage_NoSigner(t *testing.T) {
	t.Parallel()

	e := newPackageEnvWith(t, nil, testAuthz{deny: nil}, map[string]registry.State{"1.0.0": registry.Published})

	if _, err := e.resolve(t, "1.0.0"); !errors.Is(err, service.ErrNoSigner) {
		t.Fatalf("resolve with no signer = %v, want ErrNoSigner", err)
	}

	if len(e.aud.serverEntries()) == 0 {
		t.Fatal("the refusal wrote no entry")
	}

	if _, err := e.svc.VerifyPluginURL(t.Context(), "pu1.x", "f"); !errors.Is(err, service.ErrNoSigner) {
		t.Fatalf("verify with no signer = %v, want ErrNoSigner", err)
	}
}

func TestResolvePluginPackage_HostileFields(t *testing.T) {
	t.Parallel()

	e := newPackageEnv(t, map[string]registry.State{"1.0.0": registry.Published})

	for _, req := range []service.PluginPackageRequest{
		{Namespace: "ACME", Name: "payments", Version: "1.0.0"},
		{Namespace: "../x", Name: "payments", Version: "1.0.0"},
		{Namespace: "acme", Name: "pay/ments", Version: "1.0.0"},
		{Namespace: "acme", Name: "payments", Version: "1.0.0+build"},
		{Namespace: "acme", Name: "payments", Version: "Latest"},
		{Namespace: "acme", Name: strings.Repeat("a", 65), Version: "1.0.0"},
	} {
		if _, err := e.svc.ResolvePluginPackage(t.Context(), callerOf("alice"), req); !errors.Is(err,
			registry.ErrNotFound) {
			t.Errorf("%+v = %v, want ErrNotFound", req, err)
		}
	}

	if len(e.aud.serverEntries()) == 0 {
		t.Fatal("the refusals wrote no entry")
	}
}

func TestResolvePluginPackage_Authorizes(t *testing.T) {
	t.Parallel()

	cfgDeny := newPackageEnvDeny(t, "mallory")

	req := service.PluginPackageRequest{Namespace: "acme", Name: "payments", Version: "1.0.0"}

	if _, err := cfgDeny.svc.ResolvePluginPackage(t.Context(), callerOf("mallory"), req); !errors.Is(err,
		registry.ErrNotFound) {
		t.Fatalf("resolve without the read action = %v, want ErrNotFound", err)
	}

	if len(cfgDeny.aud.serverEntries()) == 0 {
		t.Fatal("the denial wrote no entry")
	}
}

// newPackageEnvDeny is newPackageEnv with an authorizer that denies subject.
func newPackageEnvDeny(t *testing.T, subject string) packageEnv {
	t.Helper()

	signer, err := pluginurl.NewSigner(sessionkeytest.NewRingHarness(t).Ring.PurposeKeys(), fixtureNow)
	if err != nil {
		t.Fatal(err)
	}

	return newPackageEnvWith(t, signer, testAuthz{deny: map[string]bool{subject: true}},
		map[string]registry.State{"1.0.0": registry.Published})
}

// countingNamespaces counts the namespace reads of a test.
type countingNamespaces struct {
	nsStub

	reads *atomic.Int32
}

func (c countingNamespaces) GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error) {
	c.reads.Add(1)

	return c.nsStub.GetNamespace(ctx, name)
}

// TestResolvePluginPackage_HostileFieldsReadNothing sends each hostile
// request straight to the service and proves that no namespace is read.
func TestResolvePluginPackage_HostileFieldsReadNothing(t *testing.T) {
	t.Parallel()

	dir, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { closeQuietly(dir) })

	reads := &atomic.Int32{}
	ns := nsStub{"Team_A": namespaceOf("Team_A", packageNS, fixtureNow())}
	cfg := config(newMemStore(), dir, ns, fixtureNow())
	cfg.Namespaces = countingNamespaces{nsStub: ns, reads: reads}

	signer, err := pluginurl.NewSigner(sessionkeytest.NewRingHarness(t).Ring.PurposeKeys(), fixtureNow)
	if err != nil {
		t.Fatal(err)
	}

	cfg.PluginURLs = signer
	cfg.Principals = principalStub{}

	svc, err := service.New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	for _, req := range []service.PluginPackageRequest{
		{Namespace: "Team_A", Name: "payments", Version: "1.0.0"},
		{Namespace: "acme", Name: "pay/ments", Version: "1.0.0"},
		{Namespace: "acme", Name: "payments", Version: "Latest"},
	} {
		if _, err := svc.ResolvePluginPackage(t.Context(), callerOf("alice"), req); !errors.Is(err,
			registry.ErrNotFound) {
			t.Errorf("%+v = %v, want ErrNotFound", req, err)
		}
	}

	if n := reads.Load(); n != 0 {
		t.Fatalf("the service read %d namespaces for hostile requests, want 0", n)
	}
}

// TestOpenSignedPluginArchive_NamespaceMadeAgain signs a URL in a namespace,
// then gives the name to a namespace with another ID. The URL opens nothing,
// for each release in the new namespace. The only entry is in the installation
// log: the URL of the old namespace writes nothing in the log of the new one.
func TestOpenSignedPluginArchive_NamespaceMadeAgain(t *testing.T) {
	t.Parallel()

	key := relKey(registry.Address{Namespace: "acme", Kind: registry.KindPlugin, Name: "payments", System: ""}, "1.0.0")

	for name, change := range map[string]func(*memStore){
		"the same release": func(*memStore) {},
		"no release":       func(s *memStore) { delete(s.releases, key) },
		"a revoked release": func(s *memStore) {
			rel := s.releases[key]
			rel.State = registry.Revoked
			s.releases[key] = rel
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPackageEnv(t, map[string]registry.State{"1.0.0": registry.Published})
			e.addArchive()

			pkg, err := e.resolve(t, "1.0.0")
			if err != nil {
				t.Fatal(err)
			}

			v, err := e.svc.VerifyPluginURL(t.Context(), pkg.URL.Token, packageArchive)
			if err != nil {
				t.Fatal(err)
			}

			e.ns["acme"] = namespaceOf("acme", "ns-zzzzzzzzzzzzzzzzzzzz", fixtureNow())
			change(e.store)

			before := len(e.aud.namespaceEntries())

			_, _, err = e.svc.OpenSignedPluginArchive(t.Context(), v, callerOf("anyone").By)
			if !errors.Is(err, registry.ErrNotFound) {
				t.Errorf("open in a namespace that was made again = %v, want ErrNotFound", err)
			}

			if got := e.aud.namespaceEntries()[before:]; len(got) != 0 {
				t.Errorf("the log of the new namespace got %+v, want no entry", got)
			}

			requireMovedEntry(t, e.aud.serverEntries(), pkg.URL)
		})
	}
}

// requireMovedEntry checks that entries, the installation log, hold one entry
// for the URL u of a namespace that was made again.
func requireMovedEntry(t *testing.T, entries []audit.Entry, u pluginurl.URL) {
	t.Helper()

	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].Subject != "alice" ||
		entries[0].Reason != "the namespace of the URL was deleted and made again" ||
		changeOf(&entries[0], "registry.urlIssuance") != u.IssuanceID ||
		changeOf(&entries[0], "registry.urlKeyId") != u.KeyID {
		t.Fatalf("installation entries = %+v, want one that names the URL and the reason", entries)
	}
}

// principalStub is a principal store by subject. The entry of a subject with
// the ID errPrincipalID fails the read.
type principalStub map[string]principal.Principal

const errPrincipalID = "error"

// anyID is the key of a record that the stub answers for each ID, as a store
// that ignores the ID does.
const anyID = "any"

func (s principalStub) GetPrincipalBySubject(_ context.Context, subject string) (principal.Principal, error) {
	p, ok := s[subject]
	if !ok {
		return principal.Principal{}, principal.ErrNotFound
	}

	if p.ID == errPrincipalID {
		return principal.Principal{}, errGrantsDown
	}

	return p, nil
}

func (s principalStub) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	if p, ok := s[anyID]; ok {
		return p, nil
	}

	for subject := range s {
		if p := s[subject]; p.ID == id || p.ID == errPrincipalID {
			return s.GetPrincipalBySubject(ctx, subject)
		}
	}

	return principal.Principal{}, principal.ErrNotFound
}

// put stores the record of alice with the ID id.
func (s principalStub) put(id string, disabledAt time.Time) {
	var p principal.Principal
	p.ID, p.Subject, p.DisabledAt = id, "alice", disabledAt
	s["alice"] = p
}

// TestOpenSignedPluginArchive_PrincipalMoved signs a URL for one principal
// record, changes the record behind the subject, and proves that the URL opens
// nothing, although the authorizer still allows the subject. The archive of the
// fixture has no blob, so ErrArchiveMissing means that each check passed.
func TestOpenSignedPluginArchive_PrincipalMoved(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		change  func(principalStub)
		want    error
		outcome audit.Outcome
	}{
		"the same record": {func(principalStub) {}, service.ErrArchiveMissing, audit.OutcomeFailure},
		"made again":      {func(s principalStub) { s.put("prn-new", time.Time{}) }, registry.ErrNotFound, audit.OutcomeDenied},
		"a store that ignores the ID": {
			func(s principalStub) {
				s.put("prn-new", time.Time{})
				s[anyID] = s["alice"]
			}, registry.ErrNotFound, audit.OutcomeDenied,
		},
		"deleted":             {func(s principalStub) { clear(s) }, registry.ErrNotFound, audit.OutcomeDenied},
		"disabled":            {func(s principalStub) { s.put("prn-old", fixtureNow()) }, registry.ErrNotFound, audit.OutcomeDenied},
		"an unreadable store": {func(s principalStub) { s.put(errPrincipalID, time.Time{}) }, registry.ErrAuthorizeFailed, audit.OutcomeFailure},
	} {
		e := newPackageEnv(t, map[string]registry.State{"1.0.0": registry.Published})
		e.addArchive()
		e.people.put("prn-old", time.Time{})

		err := e.openAfter(t, func() { tc.change(e.people) })
		if !errors.Is(err, tc.want) || errors.Is(err, errGrantsDown) {
			t.Errorf("%s: open = %v, want %v", name, err, tc.want)
		}

		// A refusal before the namespace read is in the installation scope.
		written := append(slices.Clone(e.aud.entries), e.aud.serverEntries()...)
		if len(written) == 0 {
			t.Fatalf("%s: no entry", name)
		}

		last := written[len(written)-1]
		if last.Outcome != tc.outcome || last.Subject != "alice" || changeOf(&last, "registry.urlIssuance") == "" {
			t.Errorf("%s: entry = %+v, want the outcome %s and the URL", name, last, tc.outcome)
		}
	}
}

// TestOpenSignedPluginArchive_PrincipalRenamed gives the record of the URL
// another subject and another kind after the issue. The ID stays, so the URL
// opens, and the authorizer decides on the current subject and kind.
func TestOpenSignedPluginArchive_PrincipalRenamed(t *testing.T) {
	t.Parallel()

	signer, err := pluginurl.NewSigner(sessionkeytest.NewRingHarness(t).Ring.PurposeKeys(), fixtureNow)
	if err != nil {
		t.Fatal(err)
	}

	seen := new(seenAuthz)
	e := newPackageEnvWith(t, signer, seen, map[string]registry.State{"1.0.0": registry.Published})
	e.addArchive()

	err = e.openAfter(t, func() {
		rec := e.people["alice"]
		rec.Subject, rec.Kind = "bob", principal.Kind(identity.KindService)

		clear(e.people)
		e.people["bob"] = rec
	})
	if !errors.Is(err, service.ErrArchiveMissing) {
		t.Fatalf("open = %v, want ErrArchiveMissing after each check", err)
	}

	if seen.last.Subject != "bob" || seen.last.Kind != identity.KindService {
		t.Errorf("the download authorized %q of kind %q, want bob of kind service", seen.last.Subject, seen.last.Kind)
	}
}

// tempAdminStub answers one record for each principal ID, or err.
type tempAdminStub struct {
	rec tempadmin.TempAdmin
	err error
}

func (s *tempAdminStub) GetTempAdmin(context.Context, string) (tempadmin.TempAdmin, error) {
	return s.rec, s.err
}

// TestOpenSignedPluginArchive_TemporaryAdministrator ends a temporary
// administrator after the issue. The expiry sweep did not run: the principal
// record is active. The URL opens until the end, and not from it on.
func TestOpenSignedPluginArchive_TemporaryAdministrator(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		end     time.Duration
		err     error
		want    error
		outcome audit.Outcome
	}{
		"before the end":       {time.Second, nil, service.ErrArchiveMissing, audit.OutcomeFailure},
		"at the end":           {0, nil, registry.ErrNotFound, audit.OutcomeDenied},
		"after the end":        {-time.Second, nil, registry.ErrNotFound, audit.OutcomeDenied},
		"not a temporary one":  {-time.Second, tempadmin.ErrNotFound, service.ErrArchiveMissing, audit.OutcomeFailure},
		"an unreadable record": {time.Second, errGrantsDown, registry.ErrAuthorizeFailed, audit.OutcomeFailure},
	} {
		var temp tempAdminStub

		temp.err = tempadmin.ErrNotFound
		e := newPackageEnvTemp(t, &temp)
		e.addArchive()

		err := e.openAfter(t, func() {
			temp.rec.ExpiresAt = fixtureNow().Add(tc.end)
			temp.err = tc.err
		})
		if !errors.Is(err, tc.want) || errors.Is(err, errGrantsDown) {
			t.Errorf("%s: open = %v, want %v", name, err, tc.want)
		}

		written := append(slices.Clone(e.aud.entries), e.aud.serverEntries()...)
		if len(written) == 0 {
			t.Fatalf("%s: no entry", name)
		}

		if last := written[len(written)-1]; last.Outcome != tc.outcome {
			t.Errorf("%s: entry = %+v, want the outcome %s", name, last, tc.outcome)
		}
	}
}

// TestOpenSignedPluginArchive_Administrator proves that the URL of a bootstrap
// administrator, which has no principal record, passes the check of the
// principal, and that it opens nothing when a record has the subject later.
func TestOpenSignedPluginArchive_Administrator(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		change func(principalStub)
		want   error
	}{
		"no record":           {func(principalStub) {}, service.ErrArchiveMissing},
		"a record later":      {func(s principalStub) { s.put("prn-new", time.Time{}) }, registry.ErrNotFound},
		"an unreadable store": {func(s principalStub) { s.put(errPrincipalID, time.Time{}) }, registry.ErrAuthorizeFailed},
	} {
		e := newPackageEnv(t, map[string]registry.State{"1.0.0": registry.Published})
		e.addArchive()
		clear(e.people)

		c := callerOf("alice")
		c.Principal.Admin = true

		if err := e.openAs(t, c, func() { tc.change(e.people) }); !errors.Is(err, tc.want) {
			t.Errorf("%s: open = %v, want %v", name, err, tc.want)
		}
	}
}

// openAfter signs a URL for alice, runs change, and opens the archive.
func (e packageEnv) openAfter(t *testing.T, change func()) error {
	t.Helper()

	return e.openAs(t, callerOf("alice"), change)
}

// openAs signs a URL for c, runs change, and opens the archive.
func (e packageEnv) openAs(t *testing.T, c *service.Caller, change func()) error {
	t.Helper()

	pkg, err := e.svc.ResolvePluginPackage(t.Context(), c, service.PluginPackageRequest{
		Namespace: "acme", Name: "payments", Version: "1.0.0",
	})
	if err != nil {
		t.Fatal(err)
	}

	v, err := e.svc.VerifyPluginURL(t.Context(), pkg.URL.Token, packageArchive)
	if err != nil {
		t.Fatal(err)
	}

	change()

	_, _, err = e.svc.OpenSignedPluginArchive(t.Context(), v, callerOf("anyone").By)

	return err
}

// TestResolvePluginPackage_PrincipalRefused proves that no URL goes out for a
// caller that a URL cannot be bound to, although the authorizer allows it.
func TestResolvePluginPackage_PrincipalRefused(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		prepare func(principalStub, *service.Caller)
		want    error
		outcome audit.Outcome
	}{
		"no record": {
			func(s principalStub, _ *service.Caller) { clear(s) }, registry.ErrNotFound, audit.OutcomeDenied,
		},
		"disabled": {
			func(s principalStub, _ *service.Caller) { s.put("prn-alice", fixtureNow()) },
			registry.ErrNotFound, audit.OutcomeDenied,
		},
		"unreadable": {
			func(s principalStub, _ *service.Caller) { s.put(errPrincipalID, time.Time{}) },
			registry.ErrAuthorizeFailed, audit.OutcomeFailure,
		},
		"an unreadable administrator": {
			func(s principalStub, c *service.Caller) {
				s.put(errPrincipalID, time.Time{})
				c.Principal.Admin = true
			},
			registry.ErrAuthorizeFailed, audit.OutcomeFailure,
		},
		"a job token of the starter": {
			func(_ principalStub, c *service.Caller) {
				c.Principal.Credential, c.Principal.JobID = identity.CredentialJobToken, "job-1"
			},
			registry.ErrNotFound, audit.OutcomeDenied,
		},
		"a job ID with another credential": {
			func(_ principalStub, c *service.Caller) { c.Principal.JobID = "job-1" },
			registry.ErrNotFound, audit.OutcomeDenied,
		},
		"a job token with no job ID": {
			func(_ principalStub, c *service.Caller) { c.Principal.Credential = identity.CredentialJobToken },
			registry.ErrNotFound, audit.OutcomeDenied,
		},
	} {
		e := newPackageEnv(t, map[string]registry.State{"1.0.0": registry.Published})
		c := callerOf("alice")
		tc.prepare(e.people, c)

		pkg, err := e.svc.ResolvePluginPackage(t.Context(), c, service.PluginPackageRequest{
			Namespace: "acme", Name: "payments", Version: "1.0.0",
		})
		if !errors.Is(err, tc.want) || errors.Is(err, errGrantsDown) || pkg.URL.Token != "" {
			t.Errorf("%s: resolve = %+v, %v; want %v and no URL", name, pkg, err, tc.want)
		}

		reason := "the principal of the URL has no record that is active"
		if tc.outcome == audit.OutcomeFailure {
			reason = "the principal record cannot be read"
		}

		if len(e.aud.entries) != 1 || e.aud.entries[0].Outcome != tc.outcome || e.aud.entries[0].Reason != reason {
			t.Errorf("%s: entries = %+v, want one with the outcome %s", name, e.aud.entries, tc.outcome)
		}
	}
}

// TestSignedPluginURL_Kinds proves that a URL downloads for each kind of
// principal record, and that the download authorizes its subject and its kind
// with no administrator mark. The record does not change here:
// TestOpenSignedPluginArchive_PrincipalRenamed changes it.
func TestSignedPluginURL_Kinds(t *testing.T) {
	t.Parallel()

	for _, kind := range []identity.Kind{identity.KindPerson, identity.KindService, identity.KindWorkload} {
		seen := new(seenAuthz)

		signer, err := pluginurl.NewSigner(sessionkeytest.NewRingHarness(t).Ring.PurposeKeys(), fixtureNow)
		if err != nil {
			t.Fatal(err)
		}

		e := newPackageEnvWith(t, signer, seen, map[string]registry.State{"1.0.0": registry.Published})
		e.addArchive()

		rec := e.people["alice"]
		rec.Kind = principal.Kind(kind)
		e.people["alice"] = rec

		c := callerOf("alice")
		c.Principal.Kind = kind

		if err := e.openAs(t, c, func() {}); !errors.Is(err, service.ErrArchiveMissing) {
			t.Errorf("%s: open = %v, want ErrArchiveMissing after each check", kind, err)
		}

		if seen.last.Subject != "alice" || seen.last.Kind != kind || seen.last.Admin {
			t.Errorf("%s: the download authorized %+v", kind, seen.last)
		}
	}
}

// TestOpenSignedPluginArchive_RefusalLog takes the read action from alice after
// the issue. The denied entry of the download names the URL. It goes to the log
// of the namespace only when alice still holds a grant there.
func TestOpenSignedPluginArchive_RefusalLog(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		holders service.GrantHolders
		want    namespace.Name
	}{
		"a holder of another grant":   {everyGrant{}, acme},
		"a person with no grant":      {fakeGrants{err: nil}, audit.ServerScope},
		"a failed read of the grants": {fakeGrants{err: errGrantsDown}, audit.ServerScope},
	} {
		signer, err := pluginurl.NewSigner(sessionkeytest.NewRingHarness(t).Ring.PurposeKeys(), fixtureNow)
		if err != nil {
			t.Fatal(err)
		}

		denied := map[string]bool{}
		e := newPackageEnvOf(t, packageParts{
			signer: signer, authz: testAuthz{deny: denied}, grants: nil, temp: nil, holders: tc.holders,
		}, map[string]registry.State{"1.0.0": registry.Published})
		e.addArchive()

		issued := 0

		err = e.openAfter(t, func() {
			issued = len(e.aud.entries)
			denied["alice"] = true
		})
		if !errors.Is(err, registry.ErrNotFound) {
			t.Errorf("%s: open = %v, want ErrNotFound", name, err)
		}

		got := append(slices.Clone(e.aud.entries[issued:]), e.aud.serverEntries()...)
		if len(got) != 1 {
			t.Fatalf("%s: entries = %+v, want one", name, got)
		}

		if got[0].Namespace != tc.want || got[0].Outcome != audit.OutcomeDenied || got[0].Subject != "alice" {
			t.Errorf("%s: entry = %+v, want a denied one of alice in %q", name, got[0], tc.want)
		}

		for _, key := range []string{"registry.urlIssuance", "registry.urlKeyId", "registry.urlExpiresAt"} {
			if changeOf(&got[0], key) == "" {
				t.Errorf("%s: the entry has no %s", name, key)
			}
		}
	}
}

// seenAuthz allows each action and keeps the last principal.
type seenAuthz struct{ last identity.Principal }

func (a *seenAuthz) Authorize(
	_ context.Context, p identity.Principal, _ identity.Action, _ identity.Object,
) error {
	a.last = p

	return nil
}

// otherAddressStore lists the releases of another namespace, as a store that
// ignores a part of the address does.
type otherAddressStore struct{ *memStore }

func (s otherAddressStore) List(ctx context.Context, addr registry.Address) ([]registry.Release, error) {
	releases, err := s.memStore.List(ctx, addr)
	for i := range releases {
		releases[i].Address.Namespace = "beta"
	}

	return releases, err
}

// serviceOverOtherAddresses returns a service over the stores of e whose lists
// answer releases at another address.
func serviceOverOtherAddresses(t *testing.T, e packageEnv) *service.Service {
	t.Helper()
	return packageServiceWith(t, e, func(cfg *service.Config) { cfg.Store = otherAddressStore{e.store} })
}

// packageServiceWith changes the ports of the service over the records of e.
func packageServiceWith(t *testing.T, e packageEnv, change func(*service.Config)) *service.Service {
	t.Helper()

	dir, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { closeQuietly(dir) })

	signer, err := pluginurl.NewSigner(sessionkeytest.NewRingHarness(t).Ring.PurposeKeys(), fixtureNow)
	if err != nil {
		t.Fatal(err)
	}

	cfg := configAudit(e.store, dir, e.ns, fixtureNow(),
		auditSinks{aud: e.aud, logger: slog.New(slog.DiscardHandler), onFail: func() {}})
	cfg.PluginURLs = signer
	cfg.Principals = e.people
	change(&cfg)

	svc, err := service.New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	return svc
}

// TestResolvePluginPackage_AnotherAddress proves that the service signs no URL
// for a release at an address that the request does not name.
func TestResolvePluginPackage_AnotherAddress(t *testing.T) {
	t.Parallel()

	e := newPackageEnv(t, map[string]registry.State{"1.0.0": registry.Published})
	e.svc = serviceOverOtherAddresses(t, e)

	if _, err := e.resolve(t, "1.0.0"); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("resolve of a release at another address = %v, want ErrNotFound", err)
	}

	if n := len(e.aud.entries); n != 1 || e.aud.entries[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("entries = %+v, want one denied entry", e.aud.entries)
	}
}

// TestOpenSignedPluginArchive_GrantsUnreadable proves that no archive opens
// when the grants cannot be read at the download.
func TestOpenSignedPluginArchive_GrantsUnreadable(t *testing.T) {
	t.Parallel()

	grants := grantsNamed("grt-a")
	e := newPackageEnvGrants(t, grants)
	e.addArchive()

	pkg, err := e.resolve(t, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}

	v, err := e.svc.VerifyPluginURL(t.Context(), pkg.URL.Token, packageArchive)
	if err != nil {
		t.Fatal(err)
	}

	grants.err = errGrantsDown

	archive, _, err := e.svc.OpenSignedPluginArchive(t.Context(), v, callerOf("anyone").By)
	if !errors.Is(err, registry.ErrAuthorizeFailed) || archive != nil {
		t.Fatalf("open with no readable grants = %v, want ErrAuthorizeFailed", err)
	}

	last := e.aud.entries[len(e.aud.entries)-1]
	if last.Outcome != audit.OutcomeFailure || last.Reason != "the grants of the principal cannot be read" ||
		changeOf(&last, "registry.urlIssuance") != pkg.URL.IssuanceID {
		t.Fatalf("last entry = %+v, want the failure that names the grants and the URL", last)
	}
}

const packageArchive = "pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz"

// addArchive gives version 1.0.0 an archive with no blob.
func (e packageEnv) addArchive() {
	addr := registry.Address{Namespace: "acme", Kind: registry.KindPlugin, Name: "payments", System: ""}
	rel := e.store.releases[relKey(addr, "1.0.0")]
	rel.Archives = append(rel.Archives, registry.Archive{
		Platform: "linux_amd64", FileName: packageArchive, SHA256: strings.Repeat("a", 64), Size: 1, H1: "",
	})
	e.store.releases[relKey(addr, "1.0.0")] = rel
}
