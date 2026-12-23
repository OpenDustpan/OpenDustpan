package dustpan

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// queryPath is one path of an API with the media type and a part of the body
// of its refusal.
type queryPath struct {
	path, mediaType, body string
}

func queryPaths() []queryPath {
	const (
		neutral = `"errorCode":"request.invalid-query"`
		plain   = "application/json"
	)

	return []queryPath{
		{"/api/stacks/acme/app/dev", plain, neutral},
		{"/api/user/stacks", plain, neutral},
		{"/api/dustpan/v1/namespaces/acme/deleted-units", plain, neutral},
		{"/api/dustpan/v1/maintenance", plain, neutral},
		{"/api/dustpan/v1/audit/chain", plain, neutral},
		{"/api/inventory/units", plain, neutral},
		{"/api/server/principals", plain, neutral},
		{"/api/server/metrics", plain, neutral},
		{"/api/audit/entries", plain, neutral},
		{"/api/v2/workspaces/ws-1", "application/vnd.api+json", `"code":"request.invalid-query"`},
		{"/.well-known/terraform.json", "application/vnd.api+json", `"code":"request.invalid-query"`},
		{"/v1/providers/acme/cloud/versions", "", ""},
		{"/v1/modules/acme/net/aws/versions", "", ""},
		{"/v1/mirror/acme/cloud/index.json", "", ""},
		{"/oidc/.well-known/jwks", "", ""},
		{"/tofu/state/acme/dev", "text/plain; charset=utf-8", "the query cannot be read"},
		{"/runner/v1/claim", plain, `"code":"invalid"`},
		{"/webhooks/0123456789abcdef0123456789abcdef", "", ""},
	}
}

// serveQuery serves path with the raw query and reports whether the next
// handler ran.
func serveQuery(t *testing.T, method, path, query string) (*httptest.ResponseRecorder, bool) {
	t.Helper()

	ran := false
	handler := withReadableQuery(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		ran = true

		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	req.URL.RawQuery = query

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	return rec, ran
}

// TestReadableQueryRefusesAPartThatDoesNotParse sends hostile queries to a
// path of each API. The handler must not run, the answer has the error shape
// of the adapter, and it does not repeat the query.
func TestReadableQueryRefusesAPartThatDoesNotParse(t *testing.T) {
	t.Parallel()

	for _, shape := range queryPaths() {
		for _, query := range []string{
			"tool=canary;b", ";", "canary=%", "canary=%zz", "%zz=canary", "tool=ok&name=canary;b", "a=canary&&b=%2",
		} {
			for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
				checkQueryRefusal(t, shape, method, query)
			}
		}
	}
}

func checkQueryRefusal(t *testing.T, shape queryPath, method, query string) {
	t.Helper()

	rec, ran := serveQuery(t, method, shape.path, query)
	name := method + " " + shape.path + "?" + query

	if ran || rec.Code != http.StatusBadRequest {
		t.Errorf("%s: status = %d, handler ran = %t, want 400 and false", name, rec.Code, ran)
	}

	if got := rec.Header().Get("Content-Type"); got != shape.mediaType {
		t.Errorf("%s: media type = %q, want %q", name, got, shape.mediaType)
	}

	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s: Cache-Control = %q, want no-store", name, got)
	}

	body := rec.Body.String()
	if !strings.Contains(body, shape.body) || strings.Contains(body, "canary") {
		t.Errorf("%s: body = %q, want %q and no part of the query", name, body, shape.body)
	}
}

// TestReadableQueryPassesAQueryThatParses proves that each API gets a query
// that parses, also with the escapes that the CLIs send, and that a path of no
// API passes with each query.
func TestReadableQueryPassesAQueryThatParses(t *testing.T) {
	t.Parallel()

	for _, shape := range queryPaths() {
		for _, query := range []string{
			"", "tool=a%3Bb", "page%5Bnumber%5D=1&page[size]=20", "url=https:%2F%2Fexample.com%2Fa&b", "a=1&&b=+",
		} {
			if rec, ran := serveQuery(t, http.MethodGet, shape.path, query); !ran || rec.Code != http.StatusNoContent {
				t.Errorf(
					"GET %s?%s: status = %d, handler ran = %t, want 204 and true",
					shape.path,
					query,
					rec.Code,
					ran,
				)
			}
		}
	}

	for _, path := range []string{"/", "/health/live", "/stacks/acme"} {
		if _, ran := serveQuery(t, http.MethodGet, path, "a;b"); !ran {
			t.Errorf("GET %s?a;b did not reach its handler", path)
		}
	}
}

// TestUnreadableQueryOfAnUnknownShapeIsRefused proves that a shape that
// writeUnreadableQuery does not know answers 400 and not 200.
func TestUnreadableQueryOfAnUnknownShapeIsRefused(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	writeUnreadableQuery(rec, errorShape(99))

	if rec.Code != http.StatusBadRequest || rec.Body.Len() != 0 {
		t.Fatalf("answer = %d %q, want 400 and no body", rec.Code, rec.Body.String())
	}
}

// TestUnreadableQueryMessageNamesTheEncodedForm proves that the message names
// the characters that break a query and their encoded form.
func TestUnreadableQueryMessageNamesTheEncodedForm(t *testing.T) {
	t.Parallel()

	rec, _ := serveQuery(t, http.MethodGet, "/api/inventory/units", "tool=a;b")
	for _, part := range []string{"(;) as %3B", "(%) as %25"} {
		if !strings.Contains(rec.Body.String(), part) {
			t.Errorf("body = %q, want it to hold %q", rec.Body.String(), part)
		}
	}
}
