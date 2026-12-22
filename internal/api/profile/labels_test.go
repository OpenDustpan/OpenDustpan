package profile_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// labelKeysPath is the list of the label keys of the test namespace.
const labelKeysPath = "/api/dustpan/v1/namespaces/acme/profile-labels"

// TestLabelAnswers is the hostile table of the HTTP layer for the label
// routes: each refusal answers its status and its error code, and leaves the
// label team=payments.
func TestLabelAnswers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		subject string
		body    string
		code    int
		names   []string
	}{
		{"no labels field", "admin", `{}`, http.StatusBadRequest, []string{"profile.invalid", "labels"}},
		{"labels that are not an object", "admin", `{"labels":["a"]}`, http.StatusBadRequest, nil},
		{"a value that is not a string", "admin", `{"labels":{"env":1}}`, http.StatusBadRequest, nil},
		{"an unknown field", "admin", `{"labels":{},"profile":"x"}`, http.StatusBadRequest, nil},
		{
			"a key with a space", "admin", `{"labels":{"a b":"x"}}`, http.StatusBadRequest,
			[]string{"profile.invalid"},
		},
		{
			"a value with a new line", "admin", `{"labels":{"env":"a\nb"}}`, http.StatusBadRequest,
			[]string{"profile.invalid"},
		},
		{"a caller with no profile:write", "reader", `{"labels":{"env":"x"}}`, http.StatusForbidden, nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			p := f.create(t, "app", minimalDoc)
			path := base + "/" + p.ID + "/labels"

			wantCode(t, "label team", f.do(t, send("admin", http.MethodPatch, path,
				`{"labels":{"team":"payments"}}`)), http.StatusOK)

			got := f.do(t, send(tc.subject, http.MethodPatch, path, tc.body))
			if got.code != tc.code {
				t.Fatalf("status = %d %s, want %d", got.code, got.body, tc.code)
			}

			for _, n := range tc.names {
				if !strings.Contains(got.body, n) {
					t.Errorf("body = %s, want it to name %q", got.body, n)
				}
			}

			after := f.do(t, get("reader", path))
			if after.code != http.StatusOK || !strings.Contains(after.body, `{"labels":{"team":"payments"}}`) {
				t.Errorf("labels after the refusal = %d %s, want team=payments", after.code, after.body)
			}
		})
	}
}

// TestLabelLifecycleAnswers sets, reads, changes and removes labels with
// profile:write only, lists the label keys of the namespace, and checks the
// audit entry.
func TestLabelLifecycleAnswers(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	a := f.create(t, "a", minimalDoc)
	b := f.create(t, "b", minimalDoc)

	got := f.do(t, send("writer", http.MethodPatch, base+"/"+a.ID+"/labels?reason=owner",
		`{"labels":{"team":"payments","env":"prod"}}`))
	if got.code != http.StatusOK || !strings.Contains(got.body, `{"labels":{"env":"prod","team":"payments"}}`) {
		t.Fatalf("patch = %d %s", got.code, got.body)
	}

	wantCode(t, "label b", f.do(t, send("writer", http.MethodPatch, base+"/"+b.ID+"/labels",
		`{"labels":{"env":"dev"}}`)), http.StatusOK)

	got = f.do(t, send("writer", http.MethodPatch, base+"/"+a.ID+"/labels", `{"labels":{"team":null}}`))
	if got.code != http.StatusOK || !strings.Contains(got.body, `{"labels":{"env":"prod"}}`) {
		t.Errorf("remove team = %d %s", got.code, got.body)
	}

	keys := f.do(t, get("reader", labelKeysPath))
	if keys.code != http.StatusOK ||
		!strings.Contains(keys.body, `{"labels":[{"key":"env","values":["dev","prod"]}]}`) {
		t.Errorf("label keys = %d %s", keys.code, keys.body)
	}

	l, err := f.store.List(t.Context(), "acme", audit.Page{Size: 10, Before: 0})
	if err != nil {
		t.Fatalf("audit List: %v", err)
	}

	found := false

	for _, e := range l.Entries {
		if e.Reason == "owner" && e.ObjectID == a.ID {
			found = true
		}
	}

	if !found {
		t.Errorf("audit entries = %+v, want the entry of the first patch with its reason", l.Entries)
	}
}
