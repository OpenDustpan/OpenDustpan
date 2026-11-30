package registry_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// unauthCase is one plugin handler that a principal with no subject reaches.
type unauthCase struct {
	name string
	call func(f fixture, w http.ResponseWriter, r *http.Request)
	req  func(t *testing.T) *http.Request
	// wantText is a text that the 401 body must hold.
	wantText string
}

// unauthCases returns the two plugin handlers. The service refuses a caller
// with no subject too, so the answer of the handler layer alone must differ: a
// publish with a body that does not parse answers 400 if the handler reads the
// body before it checks the subject, and a download answers the text that names
// the command that helps only when the handler refuses it, not the service.
func unauthCases() []unauthCase {
	var noSubject identity.Principal

	return []unauthCase{
		{
			name: "publish",
			call: func(f fixture, w http.ResponseWriter, r *http.Request) {
				f.handler.ServePluginPublish(w, r, noSubject, "acme")
			},
			req: func(t *testing.T) *http.Request {
				t.Helper()

				r := httptest.NewRequestWithContext(t.Context(), http.MethodPut,
					base+"/plugins/aws-extra/versions/1.0.0", strings.NewReader(`{ not json`))
				r.SetPathValue("name", "aws-extra")
				r.SetPathValue("version", "1.0.0")

				return r
			},
			wantText: "",
		},
		{
			name: "download",
			call: func(f fixture, w http.ResponseWriter, r *http.Request) {
				f.handler.ServePluginDownload(w, r, noSubject, "acme")
			},
			req: func(t *testing.T) *http.Request {
				t.Helper()

				file := "pulumi-resource-aws-extra-v1.0.0-linux-amd64.tar.gz"
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, base+"/plugins/"+file, nil)
				r.SetPathValue("file", file)

				return r
			},
			wantText: "opendustpan status",
		},
	}
}

// TestPluginRoutes_RejectUnauthenticatedBeforeService calls the plugin publish
// handler and the plugin download handler direct with a principal that has no
// subject, as a route that lost its authentication step would. Each answers 401,
// calls no function of the service (the release store gets no call) and writes
// no entry in the audit log of the registry. It fails when the subject check is
// removed from a handler.
func TestPluginRoutes_RejectUnauthenticatedBeforeService(t *testing.T) {
	t.Parallel()

	for _, tt := range unauthCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			counter := countReleaseCalls(f)

			w := httptest.NewRecorder()
			tt.call(f, w, tt.req(t))

			if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), tt.wantText) {
				t.Fatalf("answer = %d %s, want 401 with %q", w.Code, w.Body.String(), tt.wantText)
			}

			if n := counter.gets.Load() + counter.lists.Load() + counter.publishes.Load(); n != 0 {
				t.Errorf("the release store got %d calls, want 0: the handler called the service", n)
			}

			page, err := f.store.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
			if err != nil {
				t.Fatalf("list audit: %v", err)
			}

			if len(page.Entries) != 0 {
				t.Errorf("audit entries = %+v, want none", page.Entries)
			}
		})
	}
}
