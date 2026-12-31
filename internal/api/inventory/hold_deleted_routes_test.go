package inventory_test

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	apiinventory "opendustpan.org/opendustpan/internal/api/inventory"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
)

type combinedHolds struct {
	*deletedHTTP

	preview previewStore
	release releaseStub
}

func combinedRoutes(t *testing.T) *combinedHolds {
	t.Helper()
	var f combinedHolds
	f.deletedHTTP = newDeletedHTTP(t, "")
	auth := releasePolicy{identity.AdminOnly{}, ""}
	cfg, _ := guardedConfig(
		t,
		guardSpec{
			entries:      nil,
			authz:        auth,
			lifecycleErr: nil,
			scope:        fixedScope{err: nil, ids: nil, all: true},
			guard:        f.guard,
		},
	)
	cfg.Deleted, cfg.Units, cfg.Authenticator, cfg.Audit = f.deleted, f.live, releaseCaller{tokenAuthenticator{}}, f.log
	h, err := newCheckedHandler(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.store.ns, err = cfg.Namespaces.Get(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	svc := changeholdsvc.NewDeletedReleaseService(changeholdsvc.ReleaseGuard{Authorizer: auth, Audit: f.log}, &f.store)
	before := h.RegisteredPatterns()
	_, err = h.HoldAPIWithDeleted(&f.preview, f.log, &f.release, nil)
	if !errors.Is(err, apiinventory.ErrMissingDependency) ||
		!slices.Equal(h.RegisteredPatterns(), before) {
		t.Fatalf("missing service: %v", err)
	}
	api, err := h.HoldAPIWithDeleted(&f.preview, f.log, &f.release, svc)
	if err != nil {
		t.Fatal(err)
	}
	f.api = api
	checkCombinedRoutes(t, api, before)
	return &f
}

func checkCombinedRoutes(t *testing.T, api *apiinventory.Handler, before []string) {
	t.Helper()
	const path = "/api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/change-hold"
	patterns := []string{"GET " + path, "POST " + path + "/release"}
	if !slices.Equal(api.RegisteredPatterns(), append(before, patterns...)) {
		t.Fatal("expected a single pair of change hold routes")
	}
	ops := holdOperations(api, patterns)
	if len(ops) != 2 {
		t.Fatal("missing route metadata")
	}
	for i := range ops {
		op := &ops[i]
		checkHoldActions(t, *op)
		if op.Public || op.IdempotencyKey != (op.Method == http.MethodPost) || len(op.Query) != 1 ||
			op.Query[0].Name != "deletedAt" ||
			op.Query[0].Type != apidesc.QueryString ||
			op.Query[0].Required ||
			op.Query[0].Repeated {
			t.Fatalf("unexpected selector metadata: %+v", op.Query)
		}
	}
}

func TestCombinedHoldRoutes(t *testing.T) {
	t.Parallel()
	f := combinedRoutes(t)
	r := f.call(t, http.MethodGet, holdStamp, "")
	if r.Code != http.StatusOK || f.store.preview == nil || f.preview.calls != 0 {
		t.Fatalf("deleted preview: %d %s", r.Code, r.Body)
	}
	r = f.call(t, http.MethodPost, holdStamp, releaseBody)
	if r.Code != http.StatusNoContent || f.store.commit == nil || f.release.calls != 0 {
		t.Fatalf("deleted release: %d %s", r.Code, r.Body)
	}
}

func TestCombinedHoldRoutesKeepLive(t *testing.T) {
	t.Parallel()
	f := combinedRoutes(t)
	f.deleted.entries = nil
	f.live.entries = map[namespace.Name][]coreinventory.Entry{"acme": {releaseUnit()}}
	r := f.call(t, http.MethodGet, "", "")
	if r.Code != http.StatusOK || f.store.preview != nil || f.preview.calls != 1 {
		t.Fatalf("live preview: %d %s", r.Code, r.Body)
	}
	r = f.call(t, http.MethodPost, "", releaseBody)
	if r.Code != http.StatusNoContent || f.store.commit != nil || f.release.calls != 1 {
		t.Fatalf("live release: %d %s", r.Code, r.Body)
	}
}

func TestCombinedHoldRoutesNeverFallBack(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, query := range []string{"", "deletedAt", "deletedAt=%zz", "%zz=1", "other=1", holdStamp, holdStamp + "&" + holdStamp, holdStamp + "&bad=%zz"} {
			t.Run(method+"/"+query, func(t *testing.T) {
				t.Parallel()
				f := combinedRoutes(t)
				if query != "" {
					f.deleted.entries = nil
					f.live.entries = map[namespace.Name][]coreinventory.Entry{"acme": {releaseUnit()}}
				}
				f.refused(t, f.call(t, method, query, releaseBody), http.StatusNotFound)
				if f.preview.calls != 0 || f.release.calls != 0 || len(f.guard.seen) != 0 {
					t.Fatal("wrong inventory scope reached the gate or live service")
				}
			})
		}
	}
}
