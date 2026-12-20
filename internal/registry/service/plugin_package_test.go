package service_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/audit"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// packageEnv is a service with a signer over a store that holds the plugin
// releases of a test.
type packageEnv struct {
	svc   *service.Service
	store *memStore
	aud   *memAudit
	ns    nsStub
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

	cfg.PluginURLs = signer
	cfg.Authorizer = authz

	svc, err := service.New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	return packageEnv{svc: svc, store: store, aud: aud, ns: ns}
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
// then gives the name to a namespace with another ID. The URL opens nothing.
func TestOpenSignedPluginArchive_NamespaceMadeAgain(t *testing.T) {
	t.Parallel()

	e := newPackageEnv(t, map[string]registry.State{"1.0.0": registry.Published})
	addr := registry.Address{Namespace: "acme", Kind: registry.KindPlugin, Name: "payments", System: ""}

	rel := e.store.releases[relKey(addr, "1.0.0")]
	rel.Archives = append(rel.Archives, registry.Archive{
		Platform: "linux_amd64", FileName: "pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz",
		SHA256: strings.Repeat("a", 64), Size: 1, H1: "",
	})
	e.store.releases[relKey(addr, "1.0.0")] = rel

	pkg, err := e.resolve(t, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}

	v, err := e.svc.VerifyPluginURL(t.Context(), pkg.URL.Token, "pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz")
	if err != nil {
		t.Fatal(err)
	}

	e.ns["acme"] = namespaceOf("acme", "ns-zzzzzzzzzzzzzzzzzzzz", fixtureNow())

	_, _, err = e.svc.OpenSignedPluginArchive(t.Context(), v, callerOf("anyone").By)
	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("open in a namespace that was made again = %v, want ErrNotFound", err)
	}
}
