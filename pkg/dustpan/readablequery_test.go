package dustpan_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
)

// TestServerRefusesAnUnreadableQuery proves that the server refuses a query
// with a raw semicolon on routes whose handlers do not check the query, also
// for a token that is not valid. The same routes answer the escaped semicolon.
func TestServerRefusesAnUnreadableQuery(t *testing.T) {
	t.Parallel()

	handler := startedHandler(t, newEveryModuleServer(t))

	serve := func(target, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
		req.Header.Set("Authorization", "Bearer "+token)

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		return rec
	}

	for _, path := range []string{
		"/api/dustpan/v1/namespaces/acme/deleted-units",
		"/api/dustpan/v1/namespaces/acme/profiles",
		"/api/server/principals",
		"/api/user/stacks",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			for _, token := range []string{adminToken, "not-a-token"} {
				rec := serve(path+"?tool=a;b", token)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
				}

				errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, http.StatusBadRequest, rec.Body.Bytes(),
					errcodetest.Want{Code: errcode.RequestInvalidQuery, Args: nil, RequestBody: nil})
			}

			if rec := serve(path+"?other=a%3Bb", "not-a-token"); rec.Code != http.StatusUnauthorized {
				t.Fatalf("escaped query: status = %d, want 401: %s", rec.Code, rec.Body.String())
			}
		})
	}
}
