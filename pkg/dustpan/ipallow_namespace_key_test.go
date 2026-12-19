package dustpan_test

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
)

// namespaceListPatch is one change of the list of a namespace through the
// settings route: the namespace, the token of the caller, its client address,
// and the new list, with an empty list for a delete.
type namespaceListPatch struct {
	ns     string
	token  string
	remote string
	list   string
}

// namespaceSettingsRequest builds a request of p.token from p.remote to the
// settings of p.ns.
func namespaceSettingsRequest(t *testing.T, method string, p namespaceListPatch, body string) *http.Request {
	t.Helper()

	req := httptest.NewRequestWithContext(
		t.Context(), method, "/api/dustpan/v1/namespaces/"+p.ns+"/settings", strings.NewReader(body),
	)
	req.RemoteAddr = p.remote
	req.Header.Set("Authorization", "Bearer "+p.token)

	return req
}

// patchNamespaceList changes the list of p.ns with p.token from p.remote
// through PATCH /api/dustpan/v1/namespaces/{namespace}/settings. It reads the
// revision first with the same token from the same address. It answers the
// status and the body of the change.
func patchNamespaceList(t *testing.T, srv *dustpan.Server, p namespaceListPatch) (int, string) {
	t.Helper()

	h := startedHandler(t, srv)

	read := httptest.NewRecorder()
	h.ServeHTTP(read, namespaceSettingsRequest(t, http.MethodGet, p, ""))

	if read.Code != http.StatusOK {
		t.Fatalf("read the settings of %s answers %d: %s", p.ns, read.Code, read.Body.String())
	}

	value := "null"
	if p.list != "" {
		encoded, err := json.Marshal(p.list)
		if err != nil {
			t.Fatalf("encode the list: %v", err)
		}

		value = string(encoded)
	}

	req := namespaceSettingsRequest(t, http.MethodPatch, p, `{"ipAllowlist.namespace":`+value+`}`)
	req.Header.Set("Content-Type", "application/merge-patch+json")
	req.Header.Set("If-Match", read.Header().Get("ETag"))
	req.Header.Set("Idempotency-Key", "test-key-"+rand.Text())

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec.Code, rec.Body.String()
}
