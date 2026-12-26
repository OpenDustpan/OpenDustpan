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
		{"/tofu/state/acme/dev", "text/plain; charset=utf-8", "the query cannot be read"},
		{"/runner/v1/claim", plain, `"code":"invalid"`},
		{"/webhooks/0123456789abcdef0123456789abcdef", "", ""},
	}
}

// servedQuery is the answer to one query. The field ran reports whether the
// next handler ran.
type servedQuery struct {
	header http.Header
	body   string
	code   int
	ran    bool
}

// serveQuery serves path with the raw query.
func serveQuery(t *testing.T, method, path, query string) servedQuery {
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

	return servedQuery{header: rec.Header(), body: rec.Body.String(), code: rec.Code, ran: ran}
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

	got := serveQuery(t, method, shape.path, query)
	name := method + " " + shape.path + "?" + query

	if got.ran || got.code != http.StatusBadRequest {
		t.Errorf("%s: status = %d, handler ran = %t, want 400 and false", name, got.code, got.ran)
	}

	if media := got.header.Get("Content-Type"); media != shape.mediaType {
		t.Errorf("%s: media type = %q, want %q", name, media, shape.mediaType)
	}

	if cache := got.header.Get("Cache-Control"); cache != "no-store" {
		t.Errorf("%s: Cache-Control = %q, want no-store", name, cache)
	}

	if !strings.Contains(got.body, shape.body) || strings.Contains(got.body, "canary") {
		t.Errorf("%s: body = %q, want %q and no part of the query", name, got.body, shape.body)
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
			if got := serveQuery(t, http.MethodGet, shape.path, query); !got.ran || got.code != http.StatusNoContent {
				t.Errorf(
					"GET %s?%s: status = %d, handler ran = %t, want 204 and true",
					shape.path,
					query,
					got.code,
					got.ran,
				)
			}
		}
	}

	for _, path := range []string{"/", "/health/live", "/stacks/acme", "/v1/providers/acme/cloud/files/a.zip"} {
		if !serveQuery(t, http.MethodGet, path, "a;b").ran {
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

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

// TestUnreadableQueryMessageNamesTheEncodedForm proves that the message names
// the characters that break a query and their encoded form.
func TestUnreadableQueryMessageNamesTheEncodedForm(t *testing.T) {
	t.Parallel()

	got := serveQuery(t, http.MethodGet, "/api/inventory/units", "tool=a;b")
	for _, part := range []string{"(;) as %3B", "(%) as %25"} {
		if !strings.Contains(got.body, part) {
			t.Errorf("body = %q, want it to hold %q", got.body, part)
		}
	}
}
