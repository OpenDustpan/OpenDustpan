package objectcontext_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
)

// collectionPath returns the context route of the collection name in acme.
func collectionPath(name string) string {
	return "/api/dustpan/v1/namespaces/acme/collections/" + name + "/context"
}

// collectionHolds returns the checks that a caller needs for each collection
// context route on acme/payments.
func collectionHolds() []string {
	return []string{
		"namespace:read acme", "collection:read acme/" + testCollection,
		"collection:set-context acme/" + testCollection,
	}
}

// TestCollectionContextRoundTrip sets the context of a collection, reads it,
// and clears it. The write carries the collection reference of the path.
func TestCollectionContextRoundTrip(t *testing.T) {
	t.Parallel()

	store := newFakeStore()
	h := newHandler(t, newAuthorizer(collectionHolds()...), store)

	rec := serve(t, h, request{
		method: http.MethodPatch, path: collectionPath(testCollection), token: testToken,
		body: `{"owners":["group:payments"],"onCall":"pager:payments"}`,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"group:payments"`) ||
		!strings.Contains(rec.Body.String(), `"collection"`) {
		t.Fatalf("PATCH = %d %s, want 200 with the owners of the collection", rec.Code, rec.Body.String())
	}

	rec = serve(t, h, request{method: http.MethodGet, path: collectionPath(testCollection), token: testToken, body: ""})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"sections"`) {
		t.Fatalf("GET = %d %s, want 200 with sections", rec.Code, rec.Body.String())
	}

	rec = serve(
		t,
		h,
		request{method: http.MethodDelete, path: collectionPath(testCollection), token: testToken, body: ""},
	)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s, want 204", rec.Code, rec.Body.String())
	}

	if store.written() != 2 {
		t.Fatalf("writes = %d, want 2", store.written())
	}
}

// TestCollectionContextNamesTheStableID checks that the object of each
// authorization check of a collection route carries the stable ID that the
// store read, so a grant on the collection ID applies and a grant on a deleted
// collection of the same name does not.
func TestCollectionContextNamesTheStableID(t *testing.T) {
	t.Parallel()

	authz := &idAuthorizer{inner: newAuthorizer(collectionHolds()...), ids: nil, mu: sync.Mutex{}}
	h := newHandler(t, authz, newFakeStore())

	rec := serve(t, h, request{
		method: http.MethodPatch, path: collectionPath(testCollection), token: testToken, body: `{"onCall":"pager:x"}`,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH = %d %s, want 200", rec.Code, rec.Body.String())
	}

	authz.mu.Lock()
	defer authz.mu.Unlock()

	if len(authz.ids) == 0 {
		t.Fatal("no collection check ran")
	}

	for _, id := range authz.ids {
		if id != testCollectionID {
			t.Fatalf("a collection check carries the ID %q, want %q", id, testCollectionID)
		}
	}
}

// TestCollectionContextHostilePaths sends hostile collection names straight to
// the route. Each one answers the 404 of an unknown object and writes nothing.
func TestCollectionContextHostilePaths(t *testing.T) {
	t.Parallel()

	names := []string{
		"unknown", "%2e%2e", "pay%00ments", "pay%0d%0aments", "%20payments", "-payments",
		strings.Repeat("a", 300), "%C3%A9t%C3%A9", "payments%2Fother",
	}

	for _, method := range []string{http.MethodGet, http.MethodPatch, http.MethodDelete} {
		for _, name := range names {
			t.Run(method+" "+name, func(t *testing.T) {
				t.Parallel()

				store := newFakeStore()
				reads := &atomic.Int64{}
				h := newHandlerWithGuard(t, newAuthorizer(collectionHolds()...), store, nil, guardOptions{
					records:         newTestAudit(),
					limiter:         nil,
					collections:     nil,
					collectionReads: reads,
					noCollections:   false,
				})

				body := ""
				if method == http.MethodPatch {
					body = `{"onCall":"pager:x"}`
				}

				rec := serve(t, h, request{method: method, path: collectionPath(name), token: testToken, body: body})
				wantNotFound(t, rec)

				if store.written() != 0 {
					t.Fatalf("writes = %d, want 0", store.written())
				}

				// A name that fails the boundary check never reaches the store.
				// "unknown" is a valid name, so the store reads it once.
				if want := int64(map[bool]int{true: 1, false: 0}[name == "unknown"]); reads.Load() != want {
					t.Fatalf("store reads = %d, want %d", reads.Load(), want)
				}
			})
		}
	}
}

// TestCollectionContextRefusesDamagedRows sends rows that a damaged store could
// answer straight to the resolver: a row of another namespace, of another name,
// or with no valid stable ID. Each one answers 404 and writes nothing.
func TestCollectionContextRefusesDamagedRows(t *testing.T) {
	t.Parallel()

	cases := map[string]collection.Collection{
		"a row of another namespace": collectionRow(t, "other", testCollection, testCollectionID),
		"a row of another name":      collectionRow(t, "acme", "billing", testCollectionID),
		"a row with no ID":           collectionRow(t, "acme", testCollection, ""),
		"a row with a hostile ID":    collectionRow(t, "acme", testCollection, "col-1\r\nX: y"),
	}

	for name, row := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store := newFakeStore()

			// The caller may act on every object that a row names, so only the
			// check of the resolver refuses the row.
			holds := append(collectionHolds(), "namespace:read other",
				"collection:read other/"+testCollection, "collection:set-context other/"+testCollection,
				"collection:read acme/billing", "collection:set-context acme/billing")
			h := newHandlerWithGuard(t, newAuthorizer(holds...), store, nil, guardOptions{
				records: newTestAudit(), limiter: nil,
				collections:     map[string]collection.Collection{"acme/" + testCollection: row},
				collectionReads: nil, noCollections: false,
			})

			rec := serve(t, h, request{
				method: http.MethodPatch, path: collectionPath(testCollection), token: testToken,
				body: `{"onCall":"pager:x"}`,
			})
			wantNotFound(t, rec)

			if store.written() != 0 {
				t.Fatalf("writes = %d, want 0", store.written())
			}
		})
	}
}

// TestCollectionContextWithoutCollectionService checks that a server with no
// collection service answers the 404 of an unknown object.
func TestCollectionContextWithoutCollectionService(t *testing.T) {
	t.Parallel()

	store := newFakeStore()
	h := newHandlerWithGuard(t, newAuthorizer(collectionHolds()...), store, nil, guardOptions{
		records: newTestAudit(), limiter: nil, collections: nil, collectionReads: nil, noCollections: true,
	})

	rec := serve(
		t,
		h,
		request{method: http.MethodGet, path: collectionPath(testCollection), token: testToken, body: ""},
	)
	wantNotFound(t, rec)
}

// TestCollectionContextNeedsTheSetAction checks that a caller that can read the
// collection but holds no collection:set-context gets 403, writes nothing, and
// leaves one denied audit entry for each refused write.
func TestCollectionContextNeedsTheSetAction(t *testing.T) {
	t.Parallel()

	store, records := newFakeStore(), newTestAudit()
	h := newHandlerWithGuard(t, newAuthorizer(collectionHolds()[:2]...), store, nil, guardOptions{
		records: records, limiter: nil, collections: nil, collectionReads: nil, noCollections: false,
	})

	for _, method := range []string{http.MethodPatch, http.MethodDelete} {
		body := ""
		if method == http.MethodPatch {
			body = `{"onCall":"pager:x"}`
		}

		rec := serve(t, h, request{method: method, path: collectionPath(testCollection), token: testToken, body: body})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s = %d %s, want 403", method, rec.Code, rec.Body.String())
		}
	}

	if store.written() != 0 {
		t.Fatalf("writes = %d, want 0", store.written())
	}

	denied := records.denied()
	if len(denied) == 0 {
		t.Fatal("no denied audit entry for the refused writes")
	}

	for _, e := range denied {
		if e.Action != string(identity.ActionCollectionSetContext) || e.Object != "acme/"+testCollection {
			t.Fatalf(
				"denied entry = %s on %s, want collection:set-context on acme/%s",
				e.Action,
				e.Object,
				testCollection,
			)
		}
	}
}

// wantNotFound fails the test unless rec is the one 404 of an unknown object.
func wantNotFound(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"context.object-not-found"`) {
		t.Fatalf("answer = %d %s, want 404 context.object-not-found", rec.Code, rec.Body.String())
	}
}

// idAuthorizer records the collection ID of each collection object that it
// checks, and asks inner for the decision.
type idAuthorizer struct {
	inner *recordingAuthorizer
	ids   []string
	mu    sync.Mutex
}

func (a *idAuthorizer) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if obj.IsCollection() {
		a.mu.Lock()
		a.ids = append(a.ids, obj.CollectionID())
		a.mu.Unlock()
	}

	return a.inner.Authorize(ctx, p, action, obj)
}

func (a *idAuthorizer) ListObjects(
	ctx context.Context, p identity.Principal, action identity.Action,
) (identity.Scope, error) {
	return a.inner.ListObjects(ctx, p, action)
}
