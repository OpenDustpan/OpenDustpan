package profile_test

import (
	"net/http"
	"strings"
	"testing"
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
		{"showSecrets that is not a boolean", "reader", "?from=1&showSecrets=yes", http.StatusBadRequest, nil},
		{"a toProfile that is not a name", "reader", "?from=1&toProfile=A%20B", http.StatusBadRequest, nil},
		{"a toProfile that does not exist", "reader", "?from=1&toProfile=absent", http.StatusNotFound, nil},
		{"a revision that does not exist", "reader", "?from=9", http.StatusNotFound, nil},
		{"a caller with no profile:read", "writeonly", "?from=1", http.StatusForbidden, nil},
		{"a reveal with no profile:open", "reader", "?from=1&showSecrets=true", http.StatusForbidden, nil},
		{"a diff", "reader", "?from=1&to=latest", http.StatusOK, []string{
			`"from":{"profile":"` + p.ID + `","name":"app","revision":1}`, `"to":{`, `"revision":2`,
			`-  region: eu-west-1`, `+  region: us-east-1`, `{"path":"db.password","change":"unchanged"}`,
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
