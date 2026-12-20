package profile_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	apiprofile "opendustpan.org/opendustpan/internal/api/profile"
	"opendustpan.org/opendustpan/internal/profilediff"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestDiffAnswers is the hostile table of the HTTP layer for the diff route:
// each refusal answers its status and code, and no answer holds a secret
// value without showSecrets.
func TestDiffAnswers(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.create(t, "app", secretDoc)
	path := base + "/" + p.ID

	saved := f.do(t, send("admin", http.MethodPost, path+"/revisions",
		jsonString(t, map[string]string{"document": strings.Replace(secretDoc, "eu-west-1", "us-east-1", 1)})).
		withHeader("If-Match", p.ETag))
	wantCode(t, "save revision 2", saved, http.StatusCreated)

	tests := []struct {
		name    string
		subject string
		query   string
		code    int
		names   []string
	}{
		{"no from", "reader", "", http.StatusBadRequest, []string{"from"}},
		{"from that is not a revision or a tag", "reader", "?from=0", http.StatusBadRequest, nil},
		{"to that is not a revision or a tag", "reader", "?from=1&to=Bad", http.StatusBadRequest, nil},
		{"a revision with a sign", "reader", "?from=%2B1", http.StatusBadRequest, nil},
		{"a revision with a leading zero", "reader", "?from=01", http.StatusBadRequest, nil},
		{"showSecrets that is not a boolean", "reader", "?from=1&showSecrets=yes", http.StatusBadRequest, nil},
		{"a toProfile that is not a name", "reader", "?from=1&toProfile=A%20B", http.StatusBadRequest, nil},
		{"a toProfile that does not exist", "reader", "?from=1&toProfile=absent", http.StatusNotFound, nil},
		{"a revision that does not exist", "reader", "?from=9", http.StatusNotFound, nil},
		{"a caller with no profile:read", "writeonly", "?from=1", http.StatusForbidden, nil},
		{"a reveal with no profile:open", "reader", "?from=1&showSecrets=true", http.StatusForbidden, nil},
		{"a diff with no profile:open", "reader", "?from=1&to=latest", http.StatusOK, []string{
			`"from":{"profile":"` + p.ID + `","name":"app","revision":1}`, `"to":{`, `"revision":2`,
			`-  region: eu-west-1`, `+  region: us-east-1`, `{"path":"db.password","change":"present"}`,
		}},
		{"a diff with profile:open", "admin", "?from=1&to=latest", http.StatusOK, []string{
			`{"path":"db.password","change":"unchanged"}`,
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := f.do(t, get(tc.subject, path+"/diff"+tc.query))
			wantAnswer(t, got, tc.code, tc.names)

			if strings.Contains(got.body, "hunter2") {
				t.Errorf("body holds the plain secret: %s", got.body)
			}
		})
	}
}

// TestDiffRevealIsNotStored proves that a diff with showSecrets answers the
// values with Cache-Control: no-store, so that no cache keeps them.
func TestDiffRevealIsNotStored(t *testing.T) {
	t.Parallel()

	f := newSessionFixture(t, 0)
	p := f.create(t, "app", secretDoc)

	// A reveal needs a console session with a recent sign-in.
	got := f.do(t, get("admin", base+"/"+p.ID+"/diff?from=1&showSecrets=true").inSession())
	if got.code != http.StatusOK || !strings.Contains(got.body, "hunter2") {
		t.Fatalf("diff with showSecrets = %d %s", got.code, got.body)
	}

	if cache := got.header.Get("Cache-Control"); cache != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cache)
	}
}

// forgetfulDiffs is a diff service that compares the secrets for each caller,
// as if the check of profile:open in the service were removed.
type forgetfulDiffs struct{ next apiprofile.DiffService }

func (f forgetfulDiffs) Diff(
	ctx context.Context, a *profile.Actor, req profilediff.Request,
) (profilediff.Result, error) {
	got, err := f.next.Diff(ctx, a, req)
	for i := range got.Secrets {
		if got.Secrets[i].Change == profilediff.Present {
			got.Secrets[i].Change = profilediff.Unchanged
		}
	}

	return got, err
}

// TestDiffAnswersPresentWithoutOpen proves the check of the HTTP layer
// alone: with a diff service that compares for each caller, a writer with
// no profile:open who saves a guess of a secret still gets present, so a
// right guess and a wrong guess answer the same.
func TestDiffAnswersPresentWithoutOpen(t *testing.T) {
	t.Parallel()

	f := buildFixtureWith(t, keyMiddleware, func(cfg *apiprofile.Config, _ *sqlite.Store, _ *namespace.Service) {
		cfg.Diffs = forgetfulDiffs{next: cfg.Diffs}
	})
	p := f.create(t, "app", secretDoc)
	path := base + "/" + p.ID

	// The guess is the value of secretDoc.
	guess := f.do(t, send("writer", http.MethodPost, path+"/revisions",
		jsonString(t, map[string]string{"document": secretDoc})).withHeader("If-Match", p.ETag))
	wantCode(t, "save the guess", guess, http.StatusCreated)

	got := f.do(t, get("writer", path+"/diff?from=1&to=2"))
	wantAnswer(t, got, http.StatusOK, []string{`{"path":"db.password","change":"present"}`})

	if strings.Contains(got.body, "unchanged") || strings.Contains(got.body, "hunter2") {
		t.Errorf("the diff tells the writer about the value: %s", got.body)
	}
}
