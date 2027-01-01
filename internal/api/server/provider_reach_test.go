package server_test

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/proxytest"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// reachCheck is the check of a caller that a create or a change of a provider
// gives to the store.
type reachCheck = func(ctx context.Context, r principal.GroupReads, principals, groups []string) error

// allowReach is the check of a caller that has the reach of every person.
func allowReach(context.Context, principal.GroupReads, []string, []string) error { return nil }

const providersPath = "/api/server/sign-in-providers"

// makeProviderManager gives the signed-in person a role that holds only
// server:manage-sign-in.
func (e providerEnv) makeProviderManager(t *testing.T) {
	t.Helper()

	_, body := e.readSession(t, e.freshSignIn(t))

	person, err := e.store.GetPrincipalBySubject(t.Context(), body.Subject)
	if err != nil {
		t.Fatalf("read the signed-in person: %v", err)
	}

	at := e.clock.Now()
	role := access.Role{
		CreatedAt: at, UpdatedAt: at, ID: "rol-providers", Name: "provider-manager", Description: "",
		Actions: []identity.Action{identity.ActionServerManageSignIn}, BuiltIn: false,
	}

	if err := e.store.CreateRole(t.Context(), role, storetest.ServerChange(at, "role:"+role.ID)); err != nil {
		t.Fatalf("create the role: %v", err)
	}

	e.grantOnServer(t, person.ID, role.ID)
}

// makeVictim stores a person of the provider id, with the subject that the
// test person has at each identity provider, and gives it role unless role is
// empty.
func (e providerEnv) makeVictim(t *testing.T, id, role string) {
	t.Helper()

	at := e.clock.Now()
	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-victim", Subject: id + ":248289761001",
		DisplayName: "Victim", Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "",
		GroupCount: 0, BreakGlass: false,
	}

	if err := e.store.CreatePrincipal(t.Context(), p, storetest.ServerChange(at, principal.Ref(p.ID))); err != nil {
		t.Fatalf("create the person: %v", err)
	}

	if role != "" {
		e.grantOnServer(t, p.ID, role)
	}
}

// makeMappedGroup stores a group with the role installation-operator, and maps
// a group value of the provider id to it.
func (e providerEnv) makeMappedGroup(t *testing.T, id string) {
	t.Helper()

	at := e.clock.Now()
	g := principal.Group{
		CreatedAt:                at,
		UpdatedAt:                at,
		ID:                       "grp-victims",
		Name:                     "victims",
		Description:              "",
		Source:                   principal.SourceLocal,
		MemberCount:              0,
		ClosedToIdentityProvider: false,
	}

	if err := e.store.CreateGroup(t.Context(), g, storetest.ServerChange(at, principal.GroupRef(g.ID))); err != nil {
		t.Fatalf("create the group: %v", err)
	}

	obj := identity.ServerObject()
	grt := access.Grant{
		ExpiresAt: nil,
		CreatedAt: at,
		Condition: nil,
		Object:    obj,
		ID:        "grt-victims",
		Role:      access.RoleInstallationOperator,
		CreatedBy: "admin",
		Subject:   access.Subject{Kind: access.SubjectGroup, ID: g.ID},
	}

	fence, entry := storetest.GrantWrite(t, e.store, obj, at, "grant:"+grt.ID)
	if err := e.store.CreateGrant(t.Context(), grt, fence, entry, nil); err != nil {
		t.Fatalf("grant the group: %v", err)
	}

	m := principal.GroupMapping{
		CreatedAt: at, Source: principal.MembershipSourceClaim, SourceID: id, ClaimValue: "ops",
		GroupID: g.ID, CreatedBy: "admin",
	}

	err := e.store.PutGroupMapping(t.Context(), m, storetest.ServerChange(at, principal.GroupRef(g.ID)))
	if err != nil {
		t.Fatalf("map the group: %v", err)
	}
}

// providerEntries returns the audit entries of the provider id, the newest
// first.
func (e providerEnv) providerEntries(t *testing.T, id string) []audit.Entry {
	t.Helper()

	return slices.DeleteFunc(
		e.serverEntries(t),
		func(a audit.Entry) bool { return a.Object != session.ProviderRef(id) },
	)
}

// wantReachRefused checks that the answer is a 403 that has the next step and
// names no person, and that the newest entry of the provider id is a denial
// with the missing actions.
func (e providerEnv) wantReachRefused(t *testing.T, id string, status int, body string) {
	t.Helper()

	if status != http.StatusForbidden || !strings.Contains(body, "bootstrap administrator token") ||
		strings.Contains(body, "victim") || strings.Contains(body, "grp-victims") {
		t.Fatalf("answer = %d %s, want 403 with the next step and with no person and no group", status, body)
	}

	entries := e.providerEntries(t, id)
	if len(entries) == 0 || entries[0].Outcome != audit.OutcomeDenied ||
		!strings.HasPrefix(entries[0].Reason, "outside the reach of the caller: ") {
		t.Fatalf("entries = %+v, want a denial with the missing actions", entries)
	}
}

// providerKind is one kind of provider of the API: its ID, its create body and
// what the server records for its ID, and the body of a change that lets other
// people in.
type providerKind struct {
	id, body, record, change string
}

// providerKinds returns the kinds by name.
func (e providerEnv) providerKinds() map[string]providerKind {
	const (
		client = `{"version":1,"clientID":"other"}`
		keys   = "https://proxy.example/jwks.json"
	)

	return map[string]providerKind{
		"OpenID": {id: "beta", body: e.betaBody(), record: e.beta.Issuer(), change: client},
		"OAuth":  {id: "hub", body: e.hubBody(), record: e.hub.UserinfoEndpoint() + "#sub", change: client},
		"CAS": {
			id:     "campus",
			record: "cas:https://cas.example/cas#employeeNumber",
			body:   `{"id":"campus","mode":"cas","cas":{"serverURL":"https://cas.example/cas","subjectAttribute":"employeeNumber"}}`,
			change: `{"version":1,"cas":{"subjectAttribute":"mail"}}`,
		},
		"header": {
			id: "iap", record: "header:" + proxytest.Issuer + "#" + keys, body: headerBody(keys, `["10.0.0.5"]`),
			change: `{"version":1,"header":{"trustedProxies":["10.0.0.6"]}}`,
		},
	}
}

// reachCase is one state of the people of a provider ID at its create.
type reachCase struct {
	seed    func(t *testing.T, e providerEnv, k providerKind)
	admin   bool
	refused bool
}

// reachCases returns the states by name.
func reachCases() map[string]reachCase {
	operator := func(t *testing.T, e providerEnv, k providerKind) {
		t.Helper()
		e.makeVictim(t, k.id, access.RoleInstallationOperator)
	}

	return map[string]reachCase{
		"no people": {admin: false, refused: false, seed: func(*testing.T, providerEnv, providerKind) {}},
		"a person with no role": {
			admin:   false,
			refused: false,
			seed: func(t *testing.T, e providerEnv, k providerKind) {
				t.Helper()
				e.makeVictim(t, k.id, "")
			},
		},
		"a site administrator":   {admin: true, refused: false, seed: operator},
		"a person and no record": {admin: false, refused: true, seed: operator},
		"a disabled person": {admin: false, refused: true, seed: func(t *testing.T, e providerEnv, k providerKind) {
			t.Helper()
			operator(t, e, k)

			change := storetest.ServerChange(e.clock.Now(), principal.Ref("prn-victim"))
			if err := e.store.DisablePrincipal(t.Context(), "prn-victim", change); err != nil {
				t.Fatalf("disable the person: %v", err)
			}
		}},
		"the same record": {admin: false, refused: true, seed: func(t *testing.T, e providerEnv, k providerKind) {
			t.Helper()
			operator(t, e, k)

			if _, err := e.store.BindProvider(t.Context(), k.id, k.record, e.clock.Now()); err != nil {
				t.Fatalf("record the provider: %v", err)
			}
		}},
		"a mapped group": {admin: false, refused: true, seed: func(t *testing.T, e providerEnv, k providerKind) {
			t.Helper()
			e.makeMappedGroup(t, k.id)
		}},
	}
}

// TestProviderCreateNeedsTheReach proves for each kind of provider that a
// caller with only server:manage-sign-in cannot create a provider whose ID has
// people or groups with more actions, and that nothing is stored. The same
// caller can create a provider for an ID with no people.
func TestProviderCreateNeedsTheReach(t *testing.T) {
	t.Parallel()

	for name, tc := range reachCases() {
		for _, kind := range []string{"OpenID", "OAuth", "CAS", "header"} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				t.Parallel()
				checkProviderCreate(t, kind, tc)
			})
		}
	}
}

// checkProviderCreate runs the case tc of TestProviderCreateNeedsTheReach.
func checkProviderCreate(t *testing.T, kind string, tc reachCase) {
	t.Helper()

	e := newProviderEnv(t)
	k := e.providerKinds()[kind]

	if tc.admin {
		e.makeSiteAdministrator(t)
	} else {
		e.makeProviderManager(t)
	}

	tc.seed(t, e, k)

	rec := e.adminDo(t, http.MethodPost, providersPath, k.body)
	if !tc.refused {
		if rec.Code != http.StatusCreated {
			t.Fatalf("create = %d %s, want 201", rec.Code, rec.Body.String())
		}

		return
	}

	e.wantReachRefused(t, k.id, rec.Code, rec.Body.String())

	if _, err := e.store.GetProviderConfig(t.Context(), k.id); !errors.Is(err, session.ErrProviderNotFound) {
		t.Errorf("read after the refusal = %v, want ErrProviderNotFound", err)
	}
}

// TestProviderChangeNeedsTheReach proves for each kind of provider that a
// caller without the reach of its people cannot give it another client or
// enable it, and that the caller can still change its name and disable it.
func TestProviderChangeNeedsTheReach(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"OpenID", "OAuth", "CAS", "header"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			e := newProviderEnv(t)
			k := e.providerKinds()[kind]
			path := providersPath + "/" + k.id

			e.makeProviderManager(t)

			if rec := e.adminDo(t, http.MethodPost, providersPath, k.body); rec.Code != http.StatusCreated {
				t.Fatalf("create = %d %s, want 201", rec.Code, rec.Body.String())
			}

			e.makeVictim(t, k.id, access.RoleInstallationOperator)

			rec := e.adminDo(t, http.MethodPatch, path, k.change)
			e.wantReachRefused(t, k.id, rec.Code, rec.Body.String())

			for _, body := range []string{
				`{"version":1,"displayName":"Another name"}`, `{"version":2,"enabled":false}`,
			} {
				if rec = e.adminDo(t, http.MethodPatch, path, body); rec.Code != http.StatusOK {
					t.Fatalf("change %s = %d %s, want 200", body, rec.Code, rec.Body.String())
				}
			}

			rec = e.adminDo(t, http.MethodPatch, path, `{"version":3,"enabled":true}`)
			e.wantReachRefused(t, k.id, rec.Code, rec.Body.String())

			got, err := e.store.GetProviderConfig(t.Context(), k.id)
			if err != nil || got.Version != 3 || got.Enabled || got.ClientID == "other" ||
				got.CASSubjectAttribute == "mail" || slices.Contains(got.HeaderTrustedProxies, netip.MustParsePrefix("10.0.0.6/32")) {
				t.Fatalf("provider = %+v, %v; want version 3, disabled, with its settings", got, err)
			}
		})
	}
}
