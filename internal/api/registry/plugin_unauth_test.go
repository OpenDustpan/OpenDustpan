package registry_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// unauthCase is one plugin handler that a principal with no subject reaches.
type unauthCase struct {
	name string
	call func(f fixture, w http.ResponseWriter, r *http.Request)
	req  func(t *testing.T) *http.Request
	// wantText is a text that the 401 body must hold.
	wantText string
	// wantReason is the reason of the one audit entry that the 401 writes.
	wantReason string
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
				r.SetPathValue("namespace", "acme")
				r.SetPathValue("name", "aws-extra")
				r.SetPathValue("version", "1.0.0")

				return r
			},
			wantText:   "",
			wantReason: unauthenticatedPublishReason,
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
				r.SetPathValue("namespace", "acme")
				r.SetPathValue("file", file)

				return r
			},
			wantText:   "opendustpan status",
			wantReason: unauthenticatedReason,
		},
	}
}

// installEntryCount returns the number of install entries of a new store: one
// for each housekeeping purpose that acts on the installation.
func installEntryCount() int {
	n := 0
	for _, p := range principal.HousekeepingPurposes() {
		if p.ActsOnInstallation() {
			n++
		}
	}

	return n
}

// TestPluginRoutes_RejectUnauthenticatedBeforeService calls the plugin publish
// handler and the plugin download handler direct with a principal that has no
// subject, as a route that lost its authentication step would. Each answers 401,
// calls no function of the service (the release store gets no call) and writes
// one entry, the refusal of the handler, and no entry of the registry service.
// The handler gets no route context here, so the entry proves that the 401 of
// the handler always records the refusal. It fails when the subject check is
// removed from a handler, and when the handler answers 401 without the entry.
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

			page, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: 100, Before: 0})
			if err != nil {
				t.Fatalf("list audit: %v", err)
			}

			// A new store holds one install entry for each housekeeping purpose
			// that acts on the installation. Apart from them, the only entry is the
			// refusal of the handler, in the installation scope. It is the newest
			// entry. The registry service writes none: the handler did not call it.
			if len(page.Entries) != installEntryCount()+1 || len(unauthenticatedEntriesFor(t, f, tt.wantReason)) != 1 ||
				page.Entries[0].Subject != "anonymous" {
				t.Errorf("audit entries = %+v, want one denied entry of anonymous with the reason %q",
					page.Entries, tt.wantReason)
			}
		})
	}
}

// TestPluginRoutes_UnauthenticatedRefusalAlwaysRecorded sends a plugin publish
// and a plugin download with no Authorization header through the routes. Each
// answers 401 and writes one denied entry of anonymous with its fixed reason,
// in the installation scope, and no entry in the audit log of the namespace
// acme, which exists. The entry of the publish route is written by
// the error writer of the route, which takes the request as an argument; it
// fails when the route writes the 401 without the entry.
func TestPluginRoutes_UnauthenticatedRefusalAlwaysRecorded(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, method, reason string
		body                 func(f fixture) []byte
		target               func(p publishedPlugin) string
	}{
		{
			name: "publish", method: http.MethodPut, reason: unauthenticatedPublishReason,
			body:   func(fixture) []byte { return []byte(`{"files":[]}`) },
			target: func(publishedPlugin) string { return pluginVersionTarget },
		},
		{
			name: "download", method: http.MethodGet, reason: unauthenticatedReason,
			body:   func(fixture) []byte { return nil },
			target: func(p publishedPlugin) string { return p.target },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := newPublishedPlugin(t)

			got := p.f.call(t, "", tt.method, tt.target(p), tt.body(p.f))
			wantCode(t, tt.name, got, http.StatusUnauthorized)

			matched := unauthenticatedEntriesFor(t, p.f, tt.reason)
			if len(matched) != 1 || matched[0].Subject != "anonymous" {
				t.Fatalf("got %d denied entries with the reason %q, want 1 of anonymous: %+v",
					len(matched), tt.reason, matched)
			}

			// The namespace acme exists: the publish of the fixture wrote into it.
			wantNoAnonymousEntryIn(t, p.f, "acme", tt.reason)
		})
	}
}

// wantNoAnonymousEntryIn fails the test when the audit log of ns holds an entry
// of anonymous or an entry with reason. An anonymous caller lacks every action,
// so it never writes into the audit log of a namespace.
func wantNoAnonymousEntryIn(t *testing.T, f fixture, ns namespace.Name, reason string) {
	t.Helper()

	page, err := f.store.List(t.Context(), ns, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	for i := range page.Entries {
		if e := page.Entries[i]; e.Subject == "anonymous" || strings.HasPrefix(e.Reason, reason) {
			t.Errorf("the audit log of %s holds the entry of an anonymous caller: %+v", ns, e)
		}
	}
}
