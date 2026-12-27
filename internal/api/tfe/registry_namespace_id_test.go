package tfe_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

const (
	acmeID    = "ns-aaaaaaaaaaaaaaaaaaaa"
	unknownID = "ns-bbbbbbbbbbbbbbbbbbbb"
)

var errNamespaceRead = errors.New("the database does not answer")

// registryNamespaces finds the namespaces of found. A set err is the answer of
// each read.
type registryNamespaces struct {
	err   error
	found map[namespace.ID]namespace.Namespace
}

func (n registryNamespaces) NamespaceByID(_ context.Context, id namespace.ID) (namespace.Namespace, error) {
	if n.err != nil {
		return namespace.Namespace{}, n.err
	}

	ns, ok := n.found[id]
	if !ok {
		return namespace.Namespace{}, namespace.ErrNotFound
	}

	return ns, nil
}

// namespaceOf returns a namespace record with the name and the ID.
func namespaceOf(name namespace.Name, id namespace.ID) namespace.Namespace {
	return namespace.Namespace{
		CreatedAt: time.Unix(1_800_000_000, 0).UTC(), ID: id, Name: name, PrimaryInstallation: "local",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
}

// acmeByID finds the namespace acme by acmeID.
func acmeByID() registryNamespaces {
	return registryNamespaces{
		err: nil, found: map[namespace.ID]namespace.Namespace{acmeID: namespaceOf("acme", acmeID)},
	}
}

func fixtureWithNamespaces(t *testing.T, authz identity.Authorizer, n tfe.RegistryNamespaces) registryFixture {
	t.Helper()

	return buildRegistryFixtureKeys(t, registryParts{
		host: registryHost, authn: tokenAuthenticator{}, authz: authz, svc: nil, keys: nil, namespaces: n,
		noGrants: false,
	})
}

// protocolPaths are the paths of the routes that take a namespace, with the
// namespace acme.
func protocolPaths() []string {
	return []string{
		versionsPath, downloadPath, moduleVersionsPath, moduleDownloadPath, mirrorIndexPath, mirrorVersionPath,
	}
}

// withNamespace returns target with value in place of the namespace acme.
func withNamespace(target, value string) string {
	return strings.Replace(target, "/acme/", "/"+value+"/", 1)
}

// TestRegistryAddressWithNamespaceID proves that each protocol route serves the
// same release under the ID of the namespace and under its name, and that the
// file URL of a document that was read under the ID works.
func TestRegistryAddressWithNamespaceID(t *testing.T) {
	t.Parallel()

	f := fixtureWithNamespaces(t, allowAll(), acmeByID())

	for _, target := range protocolPaths() {
		byName, byID := f.get(t, target), f.get(t, withNamespace(target, acmeID))
		if byID.Code != byName.Code || byID.Code >= http.StatusBadRequest ||
			byID.Body.String() != byName.Body.String() {
			t.Errorf("GET %s with the ID = %d %s, want the answer of the name: %d %s",
				target, byID.Code, byID.Body, byName.Code, byName.Body)
		}
	}

	var doc downloadURLWire
	if err := json.Unmarshal(f.get(t, withNamespace(downloadPath, acmeID)).Body.Bytes(), &doc); err != nil {
		t.Fatalf("download document: %v", err)
	}

	file := f.serve(t, regReq{
		host:    registryHost,
		target:  strings.TrimPrefix(doc.DownloadURL, "https://"+registryHost),
		token:   "",
		headers: nil,
	})
	if file.Code != http.StatusOK {
		t.Errorf("file URL of a document read with the ID = %d %s, want 200", file.Code, file.Body)
	}
}

// TestRegistryAddressWithNamespaceIDHostile proves that a value with the form
// of an ID opens only the namespace that has this ID. The Authorizer allows
// every action, so no other layer stops the request.
func TestRegistryAddressWithNamespaceIDHostile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		namespaces registryNamespaces
		segment    string
		want       int
	}{
		{"an ID that no namespace has", acmeByID(), unknownID, http.StatusNotFound},
		{"an ID in capital letters", acmeByID(), strings.ToUpper(acmeID), http.StatusNotFound},
		{
			"a store that answers with another namespace",
			registryNamespaces{err: nil, found: map[namespace.ID]namespace.Namespace{
				unknownID: namespaceOf("acme", acmeID),
			}},
			unknownID, http.StatusNotFound,
		},
		{
			"a store that fails",
			registryNamespaces{err: errNamespaceRead, found: nil},
			acmeID, http.StatusInternalServerError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := fixtureWithNamespaces(t, allowAll(), tt.namespaces)

			for _, target := range protocolPaths() {
				rec := f.get(t, withNamespace(target, tt.segment))
				if rec.Code != tt.want {
					t.Errorf("GET %s with %q = %d %s, want %d", target, tt.segment, rec.Code, rec.Body, tt.want)
				}

				if strings.Contains(rec.Body.String(), errNamespaceRead.Error()) {
					t.Errorf("GET %s answers the text of the store: %s", target, rec.Body)
				}
			}
		})
	}
}

// resolveAddress returns the answer of the namespace resolver of f for a path
// with value in the place of the namespace. No other layer runs.
func resolveAddress(t *testing.T, f registryFixture, value string) (identity.Object, error) {
	t.Helper()

	resolve := resolverFor(t, f.handler, "GET /v1/providers/{namespace}/{type}/versions")
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, versionsPath, http.NoBody)
	req.SetPathValue("namespace", value)

	return resolve(nil, req)
}

// TestRegistryAddressRefusesHostileValues proves that the resolver itself
// refuses a value that is neither an ID nor a name.
func TestRegistryAddressRefusesHostileValues(t *testing.T) {
	t.Parallel()

	f := fixtureWithNamespaces(t, allowAll(), acmeByID())

	for _, value := range []string{"", "..", "ns-../acme", acmeID + "/..", acmeID + "\n", "ns-' OR '1'='1", "ns-\x00"} {
		if obj, err := resolveAddress(t, f, value); !errors.Is(err, namespace.ErrInvalidName) {
			t.Errorf("resolve of %q = %q, %v, want ErrInvalidName", value, obj.String(), err)
		}
	}
}

// TestRegistryStoredNameWithIDForm proves the lookup against a database that
// holds namespaces whose names have the form of an ID, as an older server could
// write them. Such a name does not resolve, and it does not hide the namespace
// that has this ID. The test fails when the resolver falls back to the name.
func TestRegistryStoredNameWithIDForm(t *testing.T) {
	t.Parallel()

	store, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := store.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	const (
		shadowID = "ns-cccccccccccccccccccc"
		orphanID = "ns-dddddddddddddddddddd"
	)

	for _, ns := range []namespace.Namespace{
		namespaceOf("acme", acmeID), namespaceOf(acmeID, shadowID), namespaceOf(unknownID, orphanID),
	} {
		if err = store.CreateNamespace(t.Context(), ns); err != nil {
			t.Fatalf("store namespace %s: %v", ns.Name, err)
		}
	}

	f := fixtureWithNamespaces(t, allowAll(), store.Issuer())

	if obj, resolveErr := resolveAddress(t, f, unknownID); !errors.Is(resolveErr, namespace.ErrNotFound) {
		t.Errorf("resolve of a stored name with the form of an ID = %q, %v, want ErrNotFound", obj.String(), resolveErr)
	}

	for id, want := range map[string]namespace.Name{acmeID: "acme", shadowID: acmeID, orphanID: unknownID} {
		if obj, resolveErr := resolveAddress(t, f, id); resolveErr != nil || obj.Namespace() != want {
			t.Errorf("resolve of the ID %s = %q, %v, want the namespace %s", id, obj.String(), resolveErr, want)
		}
	}
}

// TestRegistryAddressWithMovedNamespace proves that each route gives the ID of
// the address to the read of the service, and that a namespace that has the
// name and another ID is not served: 404 and one denied entry in the
// installation scope.
func TestRegistryAddressWithMovedNamespace(t *testing.T) {
	t.Parallel()

	for _, target := range protocolPaths() {
		f := fixtureWithNamespaces(t, allowAll(), acmeByID())
		f.reg.owner = unknownID

		if rec := f.get(t, target); rec.Code >= http.StatusBadRequest {
			t.Errorf("GET %s with the name = %d %s, want success", target, rec.Code, rec.Body)
		}

		if rec := f.get(t, withNamespace(target, acmeID)); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s with the ID of another namespace = %d %s, want 404", target, rec.Code, rec.Body)
		}

		if len(f.audits.entries) != 1 || f.audits.entries[0].Outcome != "denied" ||
			f.audits.entries[0].Namespace != audit.ServerScope ||
			!strings.Contains(f.audits.entries[0].Reason, "another namespace") {
			t.Errorf("GET %s wrote %+v, want one denied entry of the server", target, f.audits.entries)
		}
	}
}

// TestRegistryHostGateWithNamespaceID proves the object of the denied entry of
// a request for another host. The check before sign-in reads no store, so an
// ID gives an entry of the server and never of a namespace with this name. The
// check of a mirror path runs after the lookup, so its entry names the
// namespace that has the ID.
func TestRegistryHostGateWithNamespaceID(t *testing.T) {
	t.Parallel()

	const evil = "evil.example.com"

	mirror := func(target string) string {
		return withNamespace(strings.Replace(target, registryHost, evil, 1), acmeID)
	}

	for _, tt := range []struct {
		host, target string
		want         identity.Object
	}{
		{evil, withNamespace(versionsPath, acmeID), identity.ServerObject()},
		{evil, versionsPath, identity.NamespaceObject("acme")},
		{registryHost, mirror(mirrorIndexPath), identity.NamespaceObject("acme")},
		{registryHost, mirror(mirrorVersionPath), identity.NamespaceObject("acme")},
	} {
		f := fixtureWithNamespaces(t, allowAll(), acmeByID())

		rec := f.serve(t, regReq{host: tt.host, target: tt.target, token: "test-token", headers: nil})
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s on %s = %d, want 404", tt.target, tt.host, rec.Code)
		}

		if len(f.audits.entries) != 1 || f.audits.entries[0].Object != tt.want.String() {
			t.Errorf("GET %s on %s wrote %+v, want one entry for %q", tt.target, tt.host, f.audits.entries,
				tt.want.String())
		}
	}
}

// TestRegistryAddressWithNamespaceIDDenied proves that the read action is
// checked on the namespace that has the ID, that the denied audit entry names
// this namespace, and that the answer does not hold its name.
func TestRegistryAddressWithNamespaceIDDenied(t *testing.T) {
	t.Parallel()

	for _, target := range protocolPaths() {
		f := fixtureWithNamespaces(t, denyObjectAuthorizer{deny: "acme"}, acmeByID())

		rec := f.get(t, withNamespace(target, acmeID))
		if rec.Code != http.StatusForbidden {
			t.Errorf("GET %s with the ID and no grant = %d, want 403", target, rec.Code)
		}

		if strings.Contains(rec.Body.String(), "acme") {
			t.Errorf("GET %s with no grant answers the name of the namespace: %s", target, rec.Body)
		}

		if len(f.audits.entries) != 1 || f.audits.entries[0].Namespace != "acme" {
			t.Errorf("GET %s wrote %+v, want one denied entry for acme", target, f.audits.entries)
		}
	}
}

// TestRegistryAddressWithUnknownIDDenied proves that a caller without the read
// action gets the answer of a namespace that exists for an ID that no namespace
// has, with one denied entry of the server.
func TestRegistryAddressWithUnknownIDDenied(t *testing.T) {
	t.Parallel()

	denied := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionRegistryRead: true}}

	for _, target := range protocolPaths() {
		f := fixtureWithNamespaces(t, denied, acmeByID())

		known, unknown := f.get(t, withNamespace(target, acmeID)), f.get(t, withNamespace(target, unknownID))
		if unknown.Code != http.StatusForbidden || unknown.Code != known.Code ||
			unknown.Body.String() != known.Body.String() {
			t.Errorf("GET %s with an unknown ID and no grant = %d %s, want the answer of a known ID: %d %s",
				target, unknown.Code, unknown.Body, known.Code, known.Body)
		}

		entries := auditEntries(f)
		if len(entries) != 2 || entries[1].Object != identity.ServerObject().String() ||
			entries[1].Outcome != audit.OutcomeDenied {
			t.Errorf("GET %s wrote %+v, want a second denied entry for the server", target, entries)
		}
	}
}

// countedRegistry counts the lookups of a release.
type countedRegistry struct {
	*fakeRegistry

	lookups atomic.Int64
}

func (c *countedRegistry) ServableReleases(
	ctx context.Context, ns namespace.Name, name string, id namespace.ID,
) ([]registry.Release, error) {
	c.lookups.Add(1)

	return c.fakeRegistry.ServableReleases(ctx, ns, name, id)
}

func (c *countedRegistry) ServableRelease(
	ctx context.Context, ns namespace.Name, name, version string, id namespace.ID,
) (registry.Release, error) {
	c.lookups.Add(1)

	return c.fakeRegistry.ServableRelease(ctx, ns, name, version, id)
}

func (c *countedRegistry) IndexedModuleReleases(
	ctx context.Context, addr registry.Address, id namespace.ID,
) ([]registry.Release, error) {
	c.lookups.Add(1)

	return c.fakeRegistry.IndexedModuleReleases(ctx, addr, id)
}

func (c *countedRegistry) ModuleRelease(
	ctx context.Context, addr registry.Address, version string, id namespace.ID,
) (registry.Release, error) {
	c.lookups.Add(1)

	return c.fakeRegistry.ModuleRelease(ctx, addr, version, id)
}

// TestRegistryAddressWithUnknownIDStops proves that a request for an ID that no
// namespace has ends before the registry service, also for a caller with the read
// action on the installation.
func TestRegistryAddressWithUnknownIDStops(t *testing.T) {
	t.Parallel()

	for _, target := range protocolPaths() {
		svc := &countedRegistry{fakeRegistry: newFakeRegistry(), lookups: atomic.Int64{}}
		f := buildRegistryFixtureKeys(t, registryParts{
			host: registryHost, authn: tokenAuthenticator{}, authz: allowAll(), svc: svc, keys: nil,
			namespaces: acmeByID(), noGrants: false,
		})

		rec := f.get(t, withNamespace(target, unknownID))
		if n := svc.lookups.Load(); rec.Code != http.StatusNotFound || n != 0 {
			t.Errorf("GET %s with an unknown ID = %d with %d lookups, want 404 with 0", target, rec.Code, n)
		}

		// The same request with a known ID reaches the service.
		f.get(t, withNamespace(target, acmeID))

		if svc.lookups.Load() == 0 {
			t.Errorf("GET %s with a known ID made no lookup", target)
		}
	}
}

// TestRegistryFileRefusalWithNamespaceID sends a file request with a bad
// signature. The entry must not take an ID in the path as the name of a
// namespace.
func TestRegistryFileRefusalWithNamespaceID(t *testing.T) {
	t.Parallel()

	sum := strings.Repeat("a", 64)

	for value, want := range map[string]identity.Object{
		acmeID: identity.ServerObject(), "acme": identity.NamespaceObject("acme"),
	} {
		for _, target := range []string{
			"/v1/providers/" + value + "/payments/1.0.0/files/" + sum,
			"/v1/modules/" + value + "/vpc/aws/1.0.0/files/" + sum,
		} {
			f := fixtureWithNamespaces(t, allowAll(), acmeByID())

			if rec := f.get(t, target); rec.Code != http.StatusForbidden {
				t.Errorf("GET %s with no signature = %d %s, want 403", target, rec.Code, rec.Body)
			}

			if entries := auditEntries(f); len(entries) != 1 || entries[0].Object != want.String() {
				t.Errorf("GET %s wrote %+v, want one entry for %q", target, entries, want.String())
			}
		}
	}
}
