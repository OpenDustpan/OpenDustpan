package inventory_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/apidesc/headertest"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Count both paths. A replay must not cross either commit boundary.
type keyedHoldStore struct {
	*deletedHTTPStore

	records                 idempotency.Store
	liveCalls, deletedCalls int
}

func (s *keyedHoldStore) Release(ctx context.Context, _ *changehold.Release) error {
	s.liveCalls++
	return s.finish(ctx)
}

func (s *keyedHoldStore) CommitDeletedHolds(ctx context.Context, g *changeholdsvc.DeletedAuthorization) error {
	s.deletedCalls++
	if err := s.deletedHTTPStore.CommitDeletedHolds(ctx, g); err != nil {
		return err
	}
	return s.finish(ctx)
}

func (s *keyedHoldStore) finish(ctx context.Context) error {
	c, ok := idempotency.CompletionFrom(ctx)
	if !ok {
		return nil
	}
	return c.Finish(nil, func(token string, a idempotency.Answer) error {
		return s.records.Complete(ctx, c.Ref, token, a)
	})
}

func keyedHoldRoutes(t *testing.T, auth *releasePolicy, query string) (http.Handler, *keyedHoldStore) {
	t.Helper()
	f := newDeletedHTTP(t, "")
	if query == "" {
		f.deleted.entries = nil
		f.live.entries = map[namespace.Name][]coreinventory.Entry{"acme": {releaseUnit()}}
	}
	cfg, _ := guardedConfig(t, guardSpec{
		entries: nil, authz: auth, lifecycleErr: nil, scope: fixedScope{err: nil, ids: nil, all: true}, guard: f.guard,
	})
	cfg.Deleted, cfg.Units, cfg.Authenticator, cfg.Audit = f.deleted, f.live, releaseCaller{tokenAuthenticator{}}, f.log
	cfg.Records = idempotencytest.NewMemory()
	h, err := newCheckedHandler(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.store.ns, err = cfg.Namespaces.Get(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	store := &keyedHoldStore{deletedHTTPStore: &f.store, records: cfg.Records, liveCalls: 0, deletedCalls: 0}
	svc := changeholdsvc.NewDeletedReleaseService(changeholdsvc.ReleaseGuard{Authorizer: auth, Audit: f.log}, store)
	api, err := h.HoldAPIWithDeleted(&previewStore{calls: 0}, f.log, store, svc)
	if err != nil {
		t.Fatal(err)
	}
	return api, store
}

func TestHoldReleaseIdempotency(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, query   string
		live, deleted int
	}{
		{"live", "", 1, 0},
		{"deleted", holdStamp, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			auth := &releasePolicy{identity.AdminOnly{}, ""}
			api, store := keyedHoldRoutes(t, auth, tc.query)
			post := func(body string) *httptest.ResponseRecorder {
				r := httptest.NewRequestWithContext(
					t.Context(),
					http.MethodPost,
					holdURL+"/release",
					strings.NewReader(body),
				)
				r.URL.RawQuery = tc.query
				r.Header.Set("Authorization", "Bearer test-token")
				r.Header.Set("Idempotency-Key", "release-1")
				w := httptest.NewRecorder()
				api.ServeHTTP(w, r)
				return w
			}
			first, again := post(releaseBody), post(releaseBody)
			checkHoldReplay(t, first, again)
			changed := strings.Replace(releaseBody, "private explanation", "checked again", 1)
			wantRefused(t, post(changed), http.StatusUnprocessableEntity, errcode.RequestIdempotencyKeyReused)
			auth.deny = identity.ActionUnitWriteForced
			wantRefused(t, post(releaseBody), http.StatusForbidden, errcode.AccessDenied)
			if store.liveCalls != tc.live || store.deletedCalls != tc.deleted {
				t.Fatalf("release reached live %d times and deleted %d times", store.liveCalls, store.deletedCalls)
			}
		})
	}
}

func checkHoldReplay(t *testing.T, first, again *httptest.ResponseRecorder) {
	t.Helper()
	if first.Code != http.StatusNoContent || first.Body.Len() != 0 || first.Header().Get("Idempotent-Replayed") != "" {
		t.Fatalf("first release = %d %s", first.Code, first.Body)
	}
	if again.Code != http.StatusNoContent || again.Body.Len() != 0 ||
		again.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("repeat release = %d %v %s, want a replayed 204", again.Code, again.Header(), again.Body)
	}
	headertest.CheckRecord(t, "releaseUnitChangeHolds", recorded(first), recorded(again))
}
