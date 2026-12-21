package tfe_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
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
		if byID.Code != byName.Code || byID.Code >= http.StatusBadRequest || byID.Body.String() != byName.Body.String() {
			t.Errorf("GET %s with the ID = %d %s, want the answer of the name: %d %s",
				target, byID.Code, byID.Body, byName.Code, byName.Body)
		}
	}

	var doc downloadURLWire
	if err := json.Unmarshal(f.get(t, withNamespace(downloadPath, acmeID)).Body.Bytes(), &doc); err != nil {
		t.Fatalf("download document: %v", err)
	}

	file := f.serve(t, regReq{
		host: registryHost, target: strings.TrimPrefix(doc.DownloadURL, "https://"+registryHost), token: "", headers: nil,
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
		{"dot segments in an ID", acmeByID(), "ns-..%2Facme", http.StatusNotFound},
		{
			"a store that answers with another namespace",
			registryNamespaces{err: nil, found: map[namespace.ID]namespace.Namespace{
				unknownID: namespaceOf("acme", acmeID),
			}},
			unknownID, http.StatusNotFound,
		},
		{
			"a store that fails", registryNamespaces{err: errNamespaceRead, found: nil},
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

// TestRegistryNameWithIDFormIsNoAddress proves that a namespace whose name has
// the form of an ID is not served under that name: the address of a purged
// namespace must not reach a new namespace that takes the ID as its name. The
// resolver of the route answers, before any other layer.
func TestRegistryNameWithIDFormIsNoAddress(t *testing.T) {
	t.Parallel()

	f := fixtureWithNamespaces(t, allowAll(), registryNamespaces{
		err: nil, found: map[namespace.ID]namespace.Namespace{acmeID: namespaceOf(unknownID, acmeID)},
	})
	resolve := resolverFor(t, f.handler, "GET /v1/providers/{namespace}/{type}/versions")

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, versionsPath, http.NoBody)
	req.SetPathValue("namespace", unknownID)

	if obj, err := resolve(nil, req); !errors.Is(err, namespace.ErrNotFound) {
		t.Errorf("resolve of a name with the form of an ID = %q, %v, want ErrNotFound", obj.String(), err)
	}

	req.SetPathValue("namespace", acmeID)

	if obj, err := resolve(nil, req); err != nil || obj.Namespace() != unknownID {
		t.Errorf("resolve of the ID = %q, %v, want the namespace that has it", obj.String(), err)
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
