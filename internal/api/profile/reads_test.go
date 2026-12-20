package profile_test

import (
	"net/http"
	"strings"
	"testing"
)

// TestSaveReadChecksAnswers is the hostile table of the HTTP layer for the
// checks of the reads of a document: each refusal answers its status and its
// error code, and names the read.
func TestSaveReadChecksAnswers(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	b := f.create(t, "b", minimalDoc)
	f.create(t, "a", "schemaVersion: 1\nimports: [b]\n")

	tests := []struct {
		name    string
		subject string
		method  string
		path    string
		ifMatch string
		body    map[string]string
		code    int
		names   []string
	}{
		{
			name: "a cycle", subject: "admin", method: http.MethodPost, path: base + "/" + b.ID + "/revisions",
			ifMatch: b.ETag, body: map[string]string{"document": "schemaVersion: 1\nimports: [a]\n"},
			code: http.StatusUnprocessableEntity, names: []string{"profile.import-cycle", `b -\u003e a -\u003e b`},
		},
		{
			name: "an unknown import", subject: "admin", method: http.MethodPost, path: base, ifMatch: "",
			body: map[string]string{"name": "c", "document": "schemaVersion: 1\nimports: [missing]\n"},
			code: http.StatusBadRequest, names: []string{"missing"},
		},
		{
			name: "an unknown tag", subject: "admin", method: http.MethodPost, path: base, ifMatch: "",
			body: map[string]string{"name": "d", "document": "schemaVersion: 1\nimports: [b@stable]\n"},
			code: http.StatusBadRequest, names: []string{"stable"},
		},
		{
			name: "a computed name", subject: "admin", method: http.MethodPost, path: base, ifMatch: "",
			body: map[string]string{
				"name": "e", "document": "schemaVersion: 1\nvalues:\n  x: '${ profiles[values.n].values.x }'\n",
			},
			code: http.StatusBadRequest, names: []string{"string literal"},
		},
		{
			name: "an import without profile:open", subject: "writer", method: http.MethodPost, path: base, ifMatch: "",
			body: map[string]string{"name": "g", "document": "schemaVersion: 1\nimports: [b]\n"},
			code: http.StatusForbidden, names: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := send(tc.subject, tc.method, tc.path, jsonString(t, tc.body))
			if tc.ifMatch != "" {
				r = r.withHeader("If-Match", tc.ifMatch)
			}

			got := f.do(t, r)
			if got.code != tc.code {
				t.Fatalf("status = %d %s, want %d", got.code, got.body, tc.code)
			}

			for _, n := range tc.names {
				if !strings.Contains(got.body, n) {
					t.Errorf("body = %s, want it to name %q", got.body, n)
				}
			}
		})
	}
}
