package trustrulesvc_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/trustrulesvc"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestNamespaceWriteGuard bypasses the route with a fresh session and
// principal:manage-tokens, but no right to change the namespace.
func TestNamespaceWriteGuard(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"create", "update", "delete rule", "save", "rotate", "delete"} {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			stored := seededRule()
			store := &seededStore{fakeStore: &fakeStore{created: nil, entries: nil, deleted: nil}, stored: stored}
			bundles := &guardBundleStore{saved: 0, rotated: 0, deleted: nil, entries: nil}
			authz := &grants{allow: []identity.Action{identity.ActionPrincipalManageTokens}, checked: nil, err: nil}
			svc, err := trustrulesvc.NewService(trustrulesvc.Config{
				Store: store, Namespaces: fakeNamespaces{}, Principals: servicePrincipals(), Authorizer: authz,
				Reach: &fakeReach{checked: nil, err: nil}, InstallationURLs: nil, OwnIssuer: nil, CheckURL: nil,
				Bundles: bundles, Sessions: nil, Now: exchangeNow,
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx := freshSessionContext(t)
			switch op {
			case "create":
				_, err = svc.Create(ctx, person(), emptyEntry(), "acme", input())
			case "update":
				_, err = svc.Update(ctx, person(), emptyEntry(), "acme", renameInput(stored.ID, "other", 1))
			case "delete rule":
				err = svc.Delete(ctx, person(), emptyEntry(), "acme", stored.ID)
			default:
				c := bundleGuardCase{op: op, session: "fresh", caller: "person", want: identity.ErrDenied}
				err = c.run(ctx, svc, person())
			}
			if !errors.Is(err, identity.ErrDenied) || len(authz.checked) != 1 ||
				authz.checked[0] != "namespace:manage-trust-rules acme" {
				t.Fatalf("error %v, checks %v, want only a namespace denial", err, authz.checked)
			}
			if len(store.entries)+len(bundles.entries) != 0 {
				t.Fatal("write reached store")
			}
		})
	}
}
