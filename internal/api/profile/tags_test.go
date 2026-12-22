package profile_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// TestTagAnswers is the hostile table of the HTTP layer for the tag routes:
// each refusal answers its status and its error code, and leaves the tag
// stable at revision 1.
func TestTagAnswers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		subject string
		method  string
		path    string
		body    string
		code    int
		names   []string
	}{
		{
			name: "a move of latest", subject: "admin", method: http.MethodPut, path: "/tags/latest",
			body: `{"revision":1}`, code: http.StatusBadRequest, names: []string{"profile.invalid", "latest"},
		},
		{
			name: "a delete of latest", subject: "admin", method: http.MethodDelete, path: "/tags/latest",
			body: "", code: http.StatusBadRequest, names: []string{"profile.invalid", "latest"},
		},
		{
			name: "a tag name with upper case", subject: "admin", method: http.MethodPut, path: "/tags/Stable",
			body: `{"revision":1}`, code: http.StatusBadRequest, names: []string{"profile.invalid"},
		},
		{
			name: "a tag name that starts with a digit", subject: "admin", method: http.MethodPut,
			path: "/tags/1st", body: `{"revision":1}`, code: http.StatusBadRequest, names: []string{"profile.invalid"},
		},
		{
			name: "revision 0", subject: "admin", method: http.MethodPut, path: "/tags/stable",
			body: `{"revision":0}`, code: http.StatusBadRequest, names: []string{"DELETE"},
		},
		{
			name: "an unknown field", subject: "admin", method: http.MethodPut, path: "/tags/stable",
			body: `{"revision":2,"profile":"other"}`, code: http.StatusBadRequest, names: nil,
		},
		{
			name: "a revision that does not exist", subject: "admin", method: http.MethodPut,
			path: "/tags/stable", body: `{"revision":9}`, code: http.StatusNotFound,
			names: []string{"profile.not-found"},
		},
		{
			name: "a delete of a tag that does not exist", subject: "admin", method: http.MethodDelete,
			path: "/tags/never", body: "", code: http.StatusNotFound, names: []string{"profile.not-found"},
		},
		{
			name: "a read of a tag that does not exist", subject: "reader", method: http.MethodGet,
			path: "/tags/never", body: "", code: http.StatusNotFound, names: []string{"profile.not-found"},
		},
		{
			name: "a read of a revision by a tag that does not exist", subject: "reader", method: http.MethodGet,
			path: "/revisions/never", body: "", code: http.StatusNotFound, names: []string{"profile.not-found"},
		},
		{
			name: "a revision path that is not a number or a tag", subject: "reader", method: http.MethodGet,
			path: "/revisions/0", body: "", code: http.StatusBadRequest, names: nil,
		},
		{
			name: "a move with no profile:write", subject: "reader", method: http.MethodPut, path: "/tags/stable",
			body: `{"revision":2}`, code: http.StatusForbidden, names: nil,
		},
		{
			name: "a routing change with no profile:open", subject: "writer", method: http.MethodPut,
			path: "/tags/stable", body: `{"revision":2}`, code: http.StatusForbidden,
			names: []string{"profile.routing-change-needs-open", "imports"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.create(t, "b", minimalDoc)
			p := f.create(t, "app", minimalDoc)
			path := base + "/" + p.ID

			saved := f.do(t, send("admin", http.MethodPost, path+"/revisions",
				jsonString(t, map[string]string{"document": "schemaVersion: 1\nimports: [b]\n"})).
				withHeader("If-Match", p.ETag))
			wantCode(t, "save revision 2", saved, http.StatusCreated)
			wantCode(t, "tag stable", f.do(t, send("admin", http.MethodPut, path+"/tags/stable",
				`{"revision":1}`)), http.StatusOK)

			got := f.do(t, send(tc.subject, tc.method, path+tc.path, tc.body))
			if got.code != tc.code {
				t.Fatalf("status = %d %s, want %d", got.code, got.body, tc.code)
			}

			for _, n := range tc.names {
				if !strings.Contains(got.body, n) {
					t.Errorf("body = %s, want it to name %q", got.body, n)
				}
			}

			wantTag(t, f, path, "stable", 1)
		})
	}
}

// wantTag checks that the tag name of the profile at path names rev.
func wantTag(t *testing.T, f fixture, path, name string, rev int) {
	t.Helper()

	got := f.do(t, get("reader", path+"/tags/"+name))
	wantCode(t, "get tag "+name, got, http.StatusOK)

	var wire struct {
		Revision int `json:"revision"`
	}

	if err := json.Unmarshal([]byte(got.body), &wire); err != nil || wire.Revision != rev {
		t.Errorf("tag %s = %s, %v, want revision %d", name, got.body, err, rev)
	}
}

// TestTagRoutingDenialIsAudited proves that a refused tag move that is a
// routing change writes an audit entry with the outcome denied.
func TestTagRoutingDenialIsAudited(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.create(t, "b", minimalDoc)
	p := f.create(t, "app", "schemaVersion: 1\nimports: [b]\n")
	path := base + "/" + p.ID

	got := f.do(t, send("writer", http.MethodPut, path+"/tags/stable", `{"revision":1}`))
	wantCode(t, "new tag on a revision with an import", got, http.StatusForbidden)

	l, err := f.store.List(t.Context(), "acme", audit.Page{Size: 10, Before: 0})
	if err != nil {
		t.Fatalf("audit List: %v", err)
	}

	if len(l.Entries) == 0 || l.Entries[0].Outcome != audit.OutcomeDenied || l.Entries[0].ObjectID != p.ID {
		t.Errorf("newest audit entry = %+v, want a denied entry of %s", l.Entries, p.ID)
	}
}

// TestTagLifecycleAnswers creates, reads, moves and deletes a tag, and reads
// a revision by the tag.
func TestTagLifecycleAnswers(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.create(t, "app", minimalDoc)
	path := base + "/" + p.ID

	saved := f.do(t, send(
		"admin",
		http.MethodPost,
		path+"/revisions",
		jsonString(
			t,
			map[string]string{"document": "schemaVersion: 1\nvalues:\n  more: 1\n"},
		),
	).withHeader("If-Match", p.ETag))
	wantCode(t, "save revision 2", saved, http.StatusCreated)

	wantCode(t, "create", f.do(t, send("writer", http.MethodPut, path+"/tags/stable", `{"revision":1}`)),
		http.StatusOK)
	wantTag(t, f, path, "stable", 1)
	wantTag(t, f, path, "latest", 2)

	rev := f.do(t, get("reader", path+"/revisions/stable"))
	if rev.code != http.StatusOK || !strings.Contains(rev.body, `"revision":1`) {
		t.Errorf("revision by tag = %d %s, want revision 1", rev.code, rev.body)
	}

	wantCode(t, "move", f.do(t, send("writer", http.MethodPut, path+"/tags/stable", `{"revision":2}`)),
		http.StatusOK)
	wantTag(t, f, path, "stable", 2)

	list := f.do(t, get("reader", path+"/tags"))
	if list.code != http.StatusOK || strings.Index(list.body, "latest") > strings.Index(list.body, "stable") {
		t.Errorf("list = %d %s, want latest first, then stable", list.code, list.body)
	}

	wantCode(t, "delete", f.do(t, send("writer", http.MethodDelete, path+"/tags/stable?reason=done", "")),
		http.StatusNoContent)
	wantCode(t, "read after delete", f.do(t, get("reader", path+"/tags/stable")), http.StatusNotFound)
}
