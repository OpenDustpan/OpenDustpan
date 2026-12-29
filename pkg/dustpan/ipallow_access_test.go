package dustpan_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

const (
	nsAdminToken   = "ns-admin-token-0123456789abcdef0123"
	instAdminToken = "inst-admin-token-0123456789abcdef01"
	narrowToken    = "narrow-token-0123456789abcdef012345"
)

// tokenMapAuthenticator signs in fixed non-admin principals by token.
type tokenMapAuthenticator struct {
	tokens map[string]identity.Principal
}

// AuthenticateToken implements identity.Authenticator.
func (m tokenMapAuthenticator) AuthenticateToken(
	_ context.Context, token string,
) (identity.Principal, error) {
	if p, ok := m.tokens[token]; ok {
		return p, nil
	}

	return identity.Principal{}, identity.ErrUnauthenticated
}

// storePrincipal stores a person principal with subject.
func storePrincipal(t *testing.T, st *sqlite.Store, subject string) {
	t.Helper()

	p := principal.Principal{
		CreatedAt:   time.Unix(0, 0),
		UpdatedAt:   time.Unix(0, 0),
		ID:          "prn-" + subject,
		Subject:     subject,
		DisplayName: subject,
		Kind:        principal.KindPerson,
		Source:      principal.SourceLocal,
		Namespace:   "", GroupCount: 0, BreakGlass: false,
		DisabledAt: time.Time{},
	}

	createErr := st.CreatePrincipal(
		t.Context(), p, storetest.ServerChange(time.Unix(0, 0), "principal:prn-"+subject),
	)
	if createErr != nil {
		t.Fatalf("create principal %q: %v", subject, createErr)
	}
}

// storeGrant stores a grant of role on obj to the principal subject, with no
// checks: the test seeds what the access service would allow.
func storeGrant(t *testing.T, st *sqlite.Store, subject, role string, obj identity.Object) {
	t.Helper()

	storePrincipalGrant(t, st, "prn-"+subject, role, obj)
}

func storePrincipalGrant(t *testing.T, st *sqlite.Store, id, role string, obj identity.Object) {
	t.Helper()
	fence, e := storetest.GrantWrite(t, st, obj, time.Unix(0, 0), "grant:test")

	g := access.Grant{
		ExpiresAt: nil,
		CreatedAt: time.Unix(0, 0),
		Condition: nil,
		Object:    obj,
		ID:        "grt-" + id + "-" + role,
		Role:      role,
		CreatedBy: "admin",
		Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: id},
	}

	if err := st.CreateGrant(t.Context(), g, fence, e, nil); err != nil {
		t.Fatalf("create grant of %q on %q: %v", role, obj.String(), err)
	}
}

// newIPAllowlistAccessServer opens a store with the namespaces acme and
// beta, a principal nsadmin holding the admin role on acme only, and a
// principal instadmin
// holding the account-administrator role on the installation, and a principal
// narrow holding the viewer role on the collection acme/payments only, and returns a
// server over it with IP allowlists on. The server uses the real access
// authorizer over the store.
func newIPAllowlistAccessServer(t *testing.T) *dustpan.Server {
	t.Helper()

	st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	blobs, err := fs.Open(filepath.Join(t.TempDir(), "blobs"))
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := blobs.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	acme := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.Unix(0, 0),
		Name:                "acme",
		PrimaryInstallation: installationName,
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}

	if nsErr := st.CreateNamespace(t.Context(), acme); nsErr != nil {
		t.Fatalf("create namespace: %v", nsErr)
	}

	beta := acme
	beta.ID, beta.Name = namespace.NewID(), "beta"

	if nsErr := st.CreateNamespace(t.Context(), beta); nsErr != nil {
		t.Fatalf("create namespace: %v", nsErr)
	}

	storePrincipal(t, st, "nsadmin")
	storePrincipal(t, st, "instadmin")
	storeGrant(t, st, "nsadmin", access.RoleAdmin, identity.NamespaceObject("acme"))
	storeGrant(t, st, "instadmin", access.RoleAccountAdministrator, identity.ServerObject())

	payments := collection.Collection{
		CreatedAt: time.Unix(0, 0), ID: "col-payments", Ref: collection.Ref{Namespace: "acme", Name: "payments"},
	}
	entry := discoveryCollectionEntry(time.Unix(0, 0), "payments")

	if colErr := st.CreateCollection(t.Context(), payments, acme.Fence(), entry); colErr != nil {
		t.Fatalf("create collection: %v", colErr)
	}

	storePrincipal(t, st, "narrow")
	storeGrant(
		t,
		st,
		"narrow",
		access.RoleViewer,
		identity.CollectionObject("acme", "payments").WithCollectionID(payments.ID),
	)

	authn := tokenMapAuthenticator{tokens: map[string]identity.Principal{
		nsAdminToken: {
			Subject:                "nsadmin",
			DisplayName:            "nsadmin",
			Admin:                  false,
			TokenID:                "",
			TokenExpiresAt:         time.Time{},
			TemporaryAdministrator: false,
			TemporaryExpiresAt:     time.Time{},
			Kind:                   "",
			Credential:             "",
			JobID:                  "",
		},
		narrowToken: {
			Subject:                "narrow",
			DisplayName:            "narrow",
			Admin:                  false,
			TokenID:                "",
			TokenExpiresAt:         time.Time{},
			TemporaryAdministrator: false,
			TemporaryExpiresAt:     time.Time{},
			Kind:                   "",
			Credential:             "",
			JobID:                  "",
		},
		instAdminToken: {
			Subject:                "instadmin",
			DisplayName:            "instadmin",
			Admin:                  false,
			TokenID:                "",
			TokenExpiresAt:         time.Time{},
			TemporaryAdministrator: false,
			TemporaryExpiresAt:     time.Time{},
			Kind:                   "",
			Credential:             "",
			JobID:                  "",
		},
	}}

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("key wrapper: %v", err)
	}

	dustpan.SeedInstallationList(t, st, dustpan.OpenInstallationList)

	srv, err := dustpan.NewServer(append(append(signInOptions(t, st), moduleOptions(t, st)...),
		dustpan.WithInstallation(installationName),
		dustpan.WithNamespaceStore(st),
		dustpan.WithStackStore(st),
		dustpan.WithUpdateStore(st),
		dustpan.WithCheckpointStore(st),
		dustpan.WithEventStore(st),
		dustpan.WithSecretKeyStore(st),
		dustpan.WithSecretWrapper(wrapper),
		dustpan.WithWorkspaceStore(st),
		dustpan.WithStateStore(st),
		dustpan.WithBlobStore(blobs),
		dustpan.WithInventoryReader(st),
		dustpan.WithAuthenticator(authn),
		dustpan.WithSettings(st.SettingStore(), access.SettingDeclarations(), nil),
		dustpan.WithIPAllowlists(true),
		dustpan.WithIPAllowlistStore(st),
		dustpan.WithClock(func() time.Time { return time.Unix(0, 0).UTC() }),
	)...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	registerServer(srv, st, func() time.Time { return time.Unix(0, 0).UTC() })

	return srv
}

// serveIPAllowlistAccess sets (method PUT) or deletes (method DELETE) the
// list of acme with token from an address inside the list, through the
// namespace settings, and answers the status and the body.
func serveIPAllowlistAccess(
	t *testing.T, srv *dustpan.Server, method, token string,
) (int, string) {
	t.Helper()

	list := "198.51.100.0/24"
	if method == http.MethodDelete {
		list = ""
	}

	return patchNamespaceList(t, srv, namespaceListPatch{
		ns: "acme", token: token, remote: "198.51.100.7:1234", list: list,
	})
}

// TestIPAllowlistNeedsInstallationGrant proves the allowlist action lives in
// the administration family: a principal whose only grant is the admin role
// on one namespace gets 403 when it sets or deletes the list, while a
// principal with an installation-level administration grant gets 200.
func TestIPAllowlistNeedsInstallationGrant(t *testing.T) {
	t.Parallel()

	srv := newIPAllowlistAccessServer(t)

	if code, body := serveIPAllowlistAccess(t, srv, http.MethodPut, nsAdminToken); code != http.StatusForbidden {
		t.Fatalf("namespace admin PUT answers %d, want %d: %s", code, http.StatusForbidden, body)
	}

	if code, body := serveIPAllowlistAccess(t, srv, http.MethodDelete, nsAdminToken); code != http.StatusForbidden {
		t.Fatalf("namespace admin DELETE answers %d, want %d: %s", code, http.StatusForbidden, body)
	}

	if code, body := serveIPAllowlistAccess(t, srv, http.MethodPut, instAdminToken); code != http.StatusOK {
		t.Fatalf("installation admin PUT answers %d, want %d: %s", code, http.StatusOK, body)
	}

	if code, body := serveIPAllowlistAccess(t, srv, http.MethodDelete, instAdminToken); code != http.StatusOK {
		t.Fatalf("installation admin DELETE answers %d, want %d: %s", code, http.StatusOK, body)
	}
}

// listNamespacesFrom answers the names that GET /api/server/namespaces
// lists for token from the client address remote.
func listNamespacesFrom(t *testing.T, srv *dustpan.Server, token, remote string) []string {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/namespaces", nil)
	req.RemoteAddr = remote
	req.Header.Set("Authorization", "Bearer "+token)

	rec := httptest.NewRecorder()
	startedHandler(t, srv).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("list namespaces from %s answers %d: %s", remote, rec.Code, rec.Body.String())
	}

	var page namespacePageWire
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}

	names := make([]string, 0, len(page.Namespaces))
	for i := range page.Namespaces {
		names = append(names, page.Namespaces[i].Name)
	}

	return names
}

// namespaceWire is the part of a listed namespace that the test reads.
type namespaceWire struct {
	Name string `json:"name"`
}

// namespacePageWire is the part of a namespace page that the test reads.
type namespacePageWire struct {
	Namespaces []namespaceWire `json:"namespaces"`
}

// TestNamespaceListFollowsIPAllowlist proves that the installation namespace
// list leaves out a namespace whose IP allowlist does not contain the client
// address, for a principal with namespace:read on it through a grant.
func TestNamespaceListFollowsIPAllowlist(t *testing.T) {
	t.Parallel()

	srv := newIPAllowlistAccessServer(t)

	if code, body := serveIPAllowlistAccess(t, srv, http.MethodPut, instAdminToken); code != http.StatusOK {
		t.Fatalf("set the list of acme answers %d: %s", code, body)
	}

	if got := listNamespacesFrom(t, srv, nsAdminToken, "198.51.100.7:1234"); !slices.Equal(got, []string{"acme"}) {
		t.Fatalf("namespaces inside the list = %v, want [acme]", got)
	}

	if got := listNamespacesFrom(t, srv, nsAdminToken, "192.0.2.10:1234"); len(got) != 0 {
		t.Fatalf("namespaces outside the list = %v, want none", got)
	}
}

// TestEveryObjectListFollowsIPAllowlist proves that a principal whose scope
// covers every object, through a grant on the installation and not as the
// bootstrap administrator, does not list a namespace whose IP allowlist does
// not contain the client address: the namespace list leaves it out, with a
// total that leaves it out too, and the caller-access list answers all=true
// with the namespace in excluded.namespaces. From an address inside the list
// the namespace is back, and nothing is excluded.
func TestEveryObjectListFollowsIPAllowlist(t *testing.T) {
	t.Parallel()

	srv := newIPAllowlistAccessServer(t)

	if code, body := serveIPAllowlistAccess(t, srv, http.MethodPut, instAdminToken); code != http.StatusOK {
		t.Fatalf("set the list of acme answers %d: %s", code, body)
	}

	cases := []struct {
		name         string
		remote       string
		wantNames    []string
		wantExcluded []string
	}{
		{
			name:         "outside the list",
			remote:       "192.0.2.10:1234",
			wantNames:    []string{"beta"},
			wantExcluded: []string{"acme"},
		},
		{
			name:         "inside the list",
			remote:       "198.51.100.7:1234",
			wantNames:    []string{"acme", "beta"},
			wantExcluded: []string{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := listNamespacesFrom(t, srv, instAdminToken, tc.remote); !slices.Equal(got, tc.wantNames) {
				t.Fatalf("namespaces = %v, want %v", got, tc.wantNames)
			}

			if total := namespaceTotalFrom(t, srv, instAdminToken, tc.remote); total != int64(len(tc.wantNames)) {
				t.Fatalf("namespace total = %d, want %d", total, len(tc.wantNames))
			}

			all, excluded := callerAccessFrom(t, srv, instAdminToken, tc.remote)
			if !all || !slices.Equal(excluded, tc.wantExcluded) {
				t.Fatalf(
					"caller access = all %t excluded %v, want all true excluded %v",
					all,
					excluded,
					tc.wantExcluded,
				)
			}
		})
	}
}

// namespaceTotalFrom answers the total of the first page of GET
// /api/server/namespaces for token from the client address remote.
func namespaceTotalFrom(t *testing.T, srv *dustpan.Server, token, remote string) int64 {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/namespaces", nil)
	req.RemoteAddr = remote
	req.Header.Set("Authorization", "Bearer "+token)

	rec := httptest.NewRecorder()
	startedHandler(t, srv).ServeHTTP(rec, req)

	var page struct {
		Total *int64 `json:"total"`
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.Total == nil {
		t.Fatalf("decode the total of %s: %v", rec.Body.String(), err)
	}

	return *page.Total
}

// excludedWire is the excluded part of a caller-access page.
type excludedWire struct {
	Namespaces []string `json:"namespaces"`
}

// callerAccessWire is the part of a caller-access page that the test reads.
type callerAccessWire struct {
	Excluded *excludedWire `json:"excluded"`
	All      bool          `json:"all"`
}

// callerAccessFrom answers all and excluded.namespaces of GET
// /api/dustpan/v1/me/access/objects?type=namespace for token from the client
// address remote.
func callerAccessFrom(t *testing.T, srv *dustpan.Server, token, remote string) (bool, []string) {
	t.Helper()

	req := httptest.NewRequestWithContext(
		t.Context(), http.MethodGet, "/api/dustpan/v1/me/access/objects?type=namespace", nil,
	)
	req.RemoteAddr = remote
	req.Header.Set("Authorization", "Bearer "+token)

	rec := httptest.NewRecorder()
	startedHandler(t, srv).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("caller access from %s answers %d: %s", remote, rec.Code, rec.Body.String())
	}

	var page callerAccessWire

	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.Excluded == nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}

	return page.All, page.Excluded.Namespaces
}

// storePrincipalOfKind stores a principal of one kind with no namespace.
func storePrincipalOfKind(t *testing.T, st *sqlite.Store, subject string, kind principal.Kind) {
	t.Helper()

	p := principal.Principal{
		CreatedAt:   time.Unix(0, 0),
		UpdatedAt:   time.Unix(0, 0),
		ID:          "prn-" + subject,
		Subject:     subject,
		DisplayName: subject,
		Kind:        kind,
		Source:      principal.SourceLocal,
		Namespace:   "", GroupCount: 0, BreakGlass: false,
		DisabledAt: time.Time{},
	}

	createErr := st.CreatePrincipal(
		t.Context(), p, storetest.ServerChange(time.Unix(0, 0), "principal:prn-"+subject),
	)
	if createErr != nil {
		t.Fatalf("create principal %q: %v", subject, createErr)
	}
}
