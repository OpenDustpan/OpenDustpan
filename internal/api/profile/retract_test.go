package profile_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// twoRevisionDocs are the documents of revision 2 and 3 of the profile app of
// the retract tests: revision 2 imports b, so a move between revision 2 and
// another is a routing change.
const (
	importsB = "schemaVersion: 1\nimports: [b]\n"
	plainDoc = "schemaVersion: 1\nvalues:\n  x: 3\n"
)

// threeRevisions is a profile with three revisions: its path and the ETag of
// revision 3.
type threeRevisions struct {
	path string
	etag string
}

// appWithThree creates b and the profile name with three revisions (minimal,
// imports b, plain).
func appWithThree(t *testing.T, f fixture, name string) threeRevisions {
	t.Helper()

	f.create(t, "b", minimalDoc)
	p := f.create(t, name, minimalDoc)
	path := base + "/" + url.PathEscape(name)
	etag := p.ETag

	for i, doc := range []string{importsB, plainDoc} {
		got := f.do(t, send("admin", http.MethodPost, path+"/revisions",
			jsonString(t, map[string]string{"document": doc})).withHeader("If-Match", etag))
		wantCode(t, "save revision "+string(rune('2'+i)), got, http.StatusCreated)
		etag = got.header.Get("ETag")
	}

	return threeRevisions{path: path, etag: etag}
}

// TestRetractAnswers is the hostile table of the HTTP layer for the retract
// route: each refusal answers its status and its error code, and retracts
// nothing.
func TestRetractAnswers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		subject string
		rev     string
		body    string
		ifMatch bool
		stale   bool
		code    int
		names   []string
	}{
		{
			"no reason", "admin", "1", `{"replacement":3}`, false, false, http.StatusBadRequest,
			[]string{"profile.invalid", "reason"},
		},
		{
			"the newest revision", "admin", "3", `{"reason":"x"}`, false, false, http.StatusBadRequest,
			[]string{"profile.invalid", "roll back first"},
		},
		{
			"a revision path that is a tag", "admin", "stable", `{"reason":"x"}`, false, false,
			http.StatusBadRequest, nil,
		},
		{"revision 0", "admin", "0", `{"reason":"x"}`, false, false, http.StatusBadRequest, nil},
		{"an unknown field", "admin", "1", `{"reason":"x","number":2}`, false, false, http.StatusBadRequest, nil},
		{
			"a replacement that does not exist", "admin", "1", `{"replacement":9,"reason":"x"}`, false, false,
			http.StatusNotFound,
			[]string{"profile.not-found"},
		},
		{
			"a stale If-Match", "admin", "1", `{"replacement":3,"reason":"x"}`, true, true,
			http.StatusPreconditionFailed, nil,
		},
		{
			"a caller with profile:write only", "writer", "1", `{"replacement":3,"reason":"x"}`, false, false,
			http.StatusForbidden, nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			app := appWithThree(t, f, "app")
			path, etag := app.path, app.etag

			r := send(tc.subject, http.MethodPost, path+"/revisions/"+tc.rev+"/retract", tc.body)
			if tc.ifMatch {
				if tc.stale {
					etag = strings.Replace(etag, ".3", ".2", 1)
				}

				r = r.withHeader("If-Match", etag)
			}

			got := f.do(t, r)
			wantAnswer(t, got, tc.code, tc.names)

			rev := f.do(t, get("reader", path+"/revisions/1"))
			if rev.code != http.StatusOK || strings.Contains(rev.body, `"retracted"`) {
				t.Errorf("revision 1 after the refusal = %d %s, want it not retracted", rev.code, rev.body)
			}
		})
	}
}

// wantAnswer checks the status of got and that its body names each of names.
func wantAnswer(t *testing.T, got response, code int, names []string) {
	t.Helper()

	if got.code != code {
		t.Fatalf("status = %d %s, want %d", got.code, got.body, code)
	}

	for _, n := range names {
		if !strings.Contains(got.body, n) {
			t.Errorf("body = %s, want it to name %q", got.body, n)
		}
	}
}

// TestRetractAndRollbackAnswers retracts revision 2, moves its tag, refuses
// a reveal, a rollback and a tag on it, rolls back to revision 1, and refuses
// a routing change of a rollback with no profile:open.
func TestRetractAndRollbackAnswers(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	app := appWithThree(t, f, "payments/app")
	path, etag := app.path, app.etag

	wantCode(t, "tag stable", f.do(t, send("admin", http.MethodPut, path+"/tags/stable", `{"revision":2}`)),
		http.StatusOK)

	got := f.do(t, send("admin", http.MethodPost, path+"/revisions/2/retract",
		`{"replacement":1,"reason":"a secret in a plain value"}`).withHeader("If-Match", etag))
	if got.code != http.StatusOK || !strings.Contains(got.body, `"retracted":{"replacement":1`) {
		t.Fatalf("retract = %d %s", got.code, got.body)
	}

	wantTag(t, f, path, "stable", 1)

	// A path revision that is not a number from 1 to the largest 32-bit
	// number is refused at the boundary, before the service reads it.
	for _, rev := range []string{"0", "-1", "x", "2147483648", "9223372036854775807"} {
		wantCode(t, "retract of revision "+rev, f.do(t, send("admin", http.MethodPost,
			path+"/revisions/"+rev+"/retract", `{"replacement":1,"reason":"r"}`)), http.StatusBadRequest)
	}

	wantCode(t, "tag on a retracted revision", f.do(t, send("admin", http.MethodPut, path+"/tags/canary",
		`{"revision":2}`)), http.StatusBadRequest)
	wantCode(t, "rollback to a retracted revision", f.do(t, send("admin", http.MethodPost, path+"/rollback",
		`{"revision":2}`).withHeader("If-Match", etag)), http.StatusBadRequest)
	wantCode(t, "plain slash", f.do(t, send("admin", http.MethodPost, base+"/payments/app/rollback",
		`{"revision":1}`).withHeader("If-Match", etag)), http.StatusNotFound)

	refused := f.do(t, send("writer", http.MethodPost, path+"/rollback", `{"revision":2}`).
		withHeader("If-Match", etag))
	wantCode(t, "rollback by a writer to a retracted revision", refused, http.StatusBadRequest)

	rolled := f.do(t, send("writer", http.MethodPost, path+"/rollback", `{"revision":1,"reason":"back"}`).
		withHeader("If-Match", etag))
	if rolled.code != http.StatusCreated || !strings.Contains(rolled.body, `"revision":4`) {
		t.Fatalf("rollback = %d %s", rolled.code, rolled.body)
	}
}

// TestRollbackRoutingDenialIsAudited proves that a rollback to a revision
// with a new import, by a caller with no profile:open, answers 403 and writes
// a denied audit entry.
func TestRollbackRoutingDenialIsAudited(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	app := appWithThree(t, f, "app")
	path, etag := app.path, app.etag

	got := f.do(t, send("writer", http.MethodPost, path+"/rollback", `{"revision":2}`).withHeader("If-Match", etag))
	if got.code != http.StatusForbidden {
		t.Fatalf("rollback = %d %s, want 403", got.code, got.body)
	}

	l, err := f.store.List(t.Context(), "acme", audit.Page{Size: 10, Before: 0})
	if err != nil {
		t.Fatalf("audit List: %v", err)
	}

	if len(l.Entries) == 0 || l.Entries[0].Outcome != audit.OutcomeDenied {
		t.Errorf("newest audit entry = %+v, want a denied entry", l.Entries)
	}
}

// TestRollbackHidesAnImport rolls back to a revision that imports the profile
// b, once while b exists and once after its deletion. A caller with no
// profile:read gets the same answer both times. A writer, who can read the
// document, sees that b is gone.
func TestRollbackHidesAnImport(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	app := appWithThree(t, f, "app")

	rollback := func(subject string) response {
		return f.do(t, send(subject, http.MethodPost, app.path+"/rollback", `{"revision":2}`).
			withHeader("If-Match", app.etag))
	}

	exists := rollback("writeonly")
	wantCode(t, "rollback while b exists", exists, http.StatusForbidden)

	b := f.do(t, send("admin", http.MethodGet, base+"/b", ""))
	wantCode(t, "delete b", f.do(t, send("admin", http.MethodDelete, base+"/b", "").
		withHeader("If-Match", b.header.Get("ETag"))), http.StatusNoContent)

	gone := rollback("writeonly")
	if gone.code != exists.code || gone.body != exists.body {
		t.Errorf("rollback with b gone = %d %s, want the answer from before, %d %s",
			gone.code, gone.body, exists.code, exists.body)
	}

	got := rollback("writer")
	if got.code != http.StatusBadRequest || !strings.Contains(got.body, "no profile b exists") {
		t.Errorf("rollback by a writer with b gone = %d %s, want 400 with the cause", got.code, got.body)
	}
}
