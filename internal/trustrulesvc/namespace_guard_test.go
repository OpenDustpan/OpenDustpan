package trustrulesvc_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/trustrulesvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/trustrule"
)

// errUndecided is an error of the authorizer that is not a refusal.
var errUndecided = errors.New("the authorizer could not decide")

// namespaceGuardAuthz answers the namespace action: nsErr when it is set,
// else success only on the namespace allowIn. It allows every other action,
// so that a write that passes the namespace check reaches the store.
type namespaceGuardAuthz struct {
	allowIn namespace.Name
	nsErr   error
	checked []string
}

func (a *namespaceGuardAuthz) Authorize(
	_ context.Context, _ identity.Principal, action identity.Action, obj identity.Object,
) error {
	a.checked = append(a.checked, string(action)+" "+obj.String())

	if action != identity.ActionNamespaceManageTrustRules {
		return nil
	}

	if a.nsErr != nil {
		return a.nsErr
	}

	if obj == identity.NamespaceObject(a.allowIn) {
		return nil
	}

	return identity.ErrDenied
}

func (*namespaceGuardAuthz) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}, nil
}

// readCounter counts each read of the stores, the namespaces and the
// principals of one service.
type readCounter struct {
	reads int
}

type countingStore struct {
	*seededStore

	counter *readCounter
}

func (c countingStore) Get(ctx context.Context, ns namespace.Name, id trustrule.ID) (trustrule.Rule, error) {
	c.counter.reads++

	return c.seededStore.Get(ctx, ns, id)
}

func (c countingStore) List(ctx context.Context, ns namespace.Name) ([]trustrule.Rule, error) {
	c.counter.reads++

	return c.seededStore.List(ctx, ns)
}

type countingNamespaces struct {
	counter *readCounter
}

func (c countingNamespaces) Get(ctx context.Context, name namespace.Name) (namespace.Namespace, error) {
	c.counter.reads++

	return fakeNamespaces{}.Get(ctx, name)
}

func (c countingNamespaces) WritableHere(ctx context.Context, name namespace.Name) (namespace.Namespace, error) {
	c.counter.reads++

	return fakeNamespaces{}.WritableHere(ctx, name)
}

type countingBundles struct {
	*guardBundleStore

	counter *readCounter
}

func (c countingBundles) GetBundle(ctx context.Context, ns namespace.Name) (trustrule.Bundle, error) {
	c.counter.reads++

	return c.guardBundleStore.GetBundle(ctx, ns)
}

type countingPrincipals struct {
	fakePrincipals

	counter *readCounter
}

func (c countingPrincipals) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	c.counter.reads++

	return c.fakePrincipals.GetPrincipal(ctx, id)
}

// TestNamespaceWriteGuard calls each write directly, without the route
// guard, with a fresh session and every other permission. The namespace
// check must refuse the write before the service reads any rule, bundle,
// namespace or principal: a read before the check would let a caller learn
// whether a rule ID exists in a namespace that the caller cannot change.
func TestNamespaceWriteGuard(t *testing.T) {
	t.Parallel()

	authorizers := []struct {
		name    string
		allowIn namespace.Name
		nsErr   error
		want    error
	}{
		{name: "denied", allowIn: "", nsErr: nil, want: identity.ErrDenied},
		{name: "other namespace", allowIn: "other", nsErr: nil, want: identity.ErrDenied},
		{name: "undecided", allowIn: "acme", nsErr: errUndecided, want: errUndecided},
	}

	for _, a := range authorizers {
		for _, op := range []string{"create", "update", "delete rule", "save", "rotate", "delete"} {
			t.Run(a.name+"/"+op, func(t *testing.T) {
				t.Parallel()
				checkNamespaceGuard(t, op, a.allowIn, a.nsErr, a.want)
			})
		}
	}
}

func checkNamespaceGuard(t *testing.T, op string, allowIn namespace.Name, nsErr, want error) {
	t.Helper()

	stored := seededRule()
	counter := &readCounter{reads: 0}
	seeded := &seededStore{fakeStore: &fakeStore{created: nil, entries: nil, deleted: nil}, stored: stored}
	bundles := &guardBundleStore{saved: 0, rotated: 0, deleted: nil, entries: nil}
	authz := &namespaceGuardAuthz{allowIn: allowIn, nsErr: nsErr, checked: nil}

	svc, err := trustrulesvc.NewService(trustrulesvc.Config{
		Store: countingStore{seededStore: seeded, counter: counter}, Namespaces: countingNamespaces{counter: counter},
		Principals: countingPrincipals{fakePrincipals: servicePrincipals(), counter: counter}, Authorizer: authz,
		Reach: &fakeReach{checked: nil, err: nil}, InstallationURLs: nil, OwnIssuer: nil, CheckURL: nil,
		Bundles: countingBundles{guardBundleStore: bundles, counter: counter}, Sessions: nil, Now: exchangeNow,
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
		c := bundleGuardCase{op: op, session: "fresh", caller: "person", want: want}
		err = c.run(ctx, svc, person())
	}

	if !errors.Is(err, want) || len(authz.checked) != 1 || authz.checked[0] != "namespace:manage-trust-rules acme" {
		t.Fatalf("error %v, checks %v, want only a namespace refusal %v", err, authz.checked, want)
	}

	if counter.reads != 0 {
		t.Fatalf("%d reads before the namespace check, want 0", counter.reads)
	}

	if len(seeded.entries)+len(bundles.entries) != 0 {
		t.Fatal("write reached store")
	}
}
