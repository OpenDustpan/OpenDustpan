package accesstoken_test

import (
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestTokenEntriesNameTheNamespacePrincipal proves that each entry about a
// token of a service principal of a namespace names the principal, the entry of
// the inactivity sweep included.
func TestTokenEntriesNameTheNamespacePrincipal(t *testing.T) {
	t.Parallel()

	f := newFixtureAt(t, nil, sweepStart())

	nsErr := f.store.CreateNamespace(t.Context(), namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: f.clock.Now(), Name: "acme", PrimaryInstallation: "",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	})
	if nsErr != nil {
		t.Fatalf("create namespace: %v", nsErr)
	}

	at := f.clock.Now()
	p := principaltest.AsNamespaceService(principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-ci-acme", Subject: "ci-deploy",
		DisplayName: "", Kind: principal.KindService, Source: principal.SourceLocal, Namespace: "acme",
		GroupCount: 0, BreakGlass: false,
	})

	fence, e := storetest.GrantWrite(t, f.store, identity.NamespaceObject("acme"), at, principal.Ref(p.ID))
	if err := f.store.CreateNamespacePrincipal(t.Context(), p, fence, e); err != nil {
		t.Fatalf("create principal: %v", err)
	}

	check := func(step, tokenID string) {
		t.Helper()

		got, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Before: 0, Size: audit.MaxPageSize})
		if err != nil {
			t.Fatalf("%s: list the entries: %v", step, err)
		}

		// The newest entry of the token comes first. The sweep also ends the
		// account of a person in the same run.
		i := slices.IndexFunc(got.Entries, func(e audit.Entry) bool {
			return e.Object == accesstoken.TokenRef(p.ID, tokenID)
		})
		if i < 0 {
			t.Fatalf("%s: no entry of the token %q", step, tokenID)
		}

		values := map[string]string{}
		for _, c := range got.Entries[i].Changes {
			values[c.Key] = c.New
		}

		if values[access.EntryNameKey] != "ci-deploy" || values[access.EntryNamespaceKey] != "acme" {
			t.Errorf("%s: the entry holds %v, want ci-deploy of acme", step, values)
		}
	}

	tok, _ := f.createLong(t, p, "deploy")
	check("create", tok.ID)

	_, listErr := f.svc.SetServiceIPAllowlist(t.Context(), admin(), caller(), tok.ID, []string{"192.0.2.0/24"})
	if listErr != nil {
		t.Fatalf("set the IP allowlist: %v", listErr)
	}

	check("IP allowlist", tok.ID)

	rot, _, err := f.rotate(t.Context(), tok.ID, accesstoken.RotateInput{
		OldEndsAt: nil, ExpiresAt: time.Time{}, ID: "", Scope: 0,
	})
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}

	check("rotate", tok.ID)

	if err := f.svc.Revoke(t.Context(), admin(), caller(), accesstoken.ScopeService, rot.New.ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	check("revoke", rot.New.ID)

	idle, _ := f.createLong(t, p, "idle")
	f.clock.Advance(accesstoken.DefaultInactivity + time.Hour)

	if _, err := f.svc.SweepInactive(t.Context(), caller()); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	check("sweep", idle.ID)
}
