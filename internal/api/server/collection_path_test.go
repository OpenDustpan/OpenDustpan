package server_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestGrantRoutesRefuseAnInvalidCollectionName names collections that no
// collection can be, as a caller that passes every authorization. So only the
// check of the path can refuse the name.
func TestGrantRoutesRefuseAnInvalidCollectionName(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	for _, name := range []string{"zz", strings.Repeat("a", 41), "web-", "a.b.c", "web/prod", "web\nprod", "café"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			req := httptest.NewRequestWithContext(t.Context(), method,
				"/api/server/namespaces/acme/collections/"+url.PathEscape(name)+"/grants", strings.NewReader(`{}`))
			req.Header.Set("Authorization", "Bearer alice")

			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "request.invalid-object") {
				t.Errorf(
					"%s %q = %d %s, want 400 with request.invalid-object",
					method,
					name,
					rec.Code,
					rec.Body.String(),
				)
			}
		}
	}
}
