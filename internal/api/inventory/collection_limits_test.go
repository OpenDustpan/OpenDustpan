package inventory_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/limittest"
)

// TestCollectionListUnderAnAccessLimit proves that the list leaves out the collection
// that a limit hides, and that it answers an error with no name when the server cannot
// ask the limits for one collection.
func TestCollectionListUnderAnAccessLimit(t *testing.T) {
	t.Parallel()

	const path = "/api/dustpan/v1/namespaces/acme/collections"

	for name, tc := range map[string]struct {
		broken string
		code   int
		shown  []string
		absent []string
	}{
		"a hidden collection": {"", http.StatusOK, []string{`"new"`}, []string{`"old"`}},
		"a limit with no answer": {
			"acme/new", http.StatusInternalServerError, nil,
			[]string{`"new"`, `"old"`, limittest.ErrBroken.Error()},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newMoveFixture(t, limittest.New(t, selectiveAuthorizer{deny: nil}, limittest.Limit{
				InHidden: nil, Broken: tc.broken, Purged: "", Actions: []string{"collection:read", "namespace:read"},
				Policy: `forbid (principal, action == OpenDustpan::Action::"collection:read", ` +
					`resource == OpenDustpan::Object::"acme/old");`,
			}).Authorizer)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
			req.Header.Set("Authorization", "token test-token")

			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)

			body := rec.Body.String()
			if rec.Code != tc.code {
				t.Fatalf("answer = %d %s, want %d", rec.Code, body, tc.code)
			}

			wantTexts(t, body, tc.shown, tc.absent)
		})
	}
}

// wantTexts fails the test unless body holds each text of shown and no text of absent.
func wantTexts(t *testing.T, body string, shown, absent []string) {
	t.Helper()

	for _, want := range shown {
		if !strings.Contains(body, want) {
			t.Errorf("answer = %s, want %s", body, want)
		}
	}

	for _, bad := range absent {
		if strings.Contains(body, bad) {
			t.Errorf("answer = %s, want no %s", body, bad)
		}
	}
}
