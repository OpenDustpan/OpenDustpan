package tofuunit_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestPlaceEntryNamesAnIgnoredProject proves that the audit entry of a
// placement that a rule chose says when the request named a project that the
// placement did not use, and that it prints no text of the request that is not
// a collection name.
func TestPlaceEntryNamesAnIgnoredProject(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		project string
		want    string
		without string
	}{
		{name: "no project", project: "", want: "to=col-1;rule=rule-7", without: "project="},
		{name: "any project", project: "*", want: "to=col-1;rule=rule-7", without: "project="},
		{
			name:    "a project that no collection used",
			project: "web",
			want:    "rule=rule-7;project=web ignored",
			without: "",
		},
		{
			name: "a project that is not a name", project: "a\nb;rule=other",
			want: "rule=rule-7;project=not a collection name ignored", without: "other",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			placer := &tofuunit.Placer{
				Rules: newRules(testRule(), nil), Collections: collectionsStub{id: "col-1", found: true, err: nil},
			}

			httpReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(""))
			if err != nil {
				t.Fatalf("new request: %v", err)
			}

			var principal identity.Principal

			principal.Subject = "alice"

			got, err := placer.Place(t.Context(), tofuunit.PlaceRequest{
				Request: httpReq, Principal: principal, Ref: newRef(t), Project: tc.project,
				Guard: newGuard(nil), Namespaces: namespacesStub{err: nil}, Workspaces: workspacesStub{exists: false},
			})
			if err != nil {
				t.Fatalf("Place: %v", err)
			}

			if !strings.Contains(got.Entry.Version, tc.want) {
				t.Errorf("entry version = %q, want it to hold %q", got.Entry.Version, tc.want)
			}

			if tc.without != "" && strings.Contains(got.Entry.Version, tc.without) {
				t.Errorf("entry version = %q, want it without %q", got.Entry.Version, tc.without)
			}
		})
	}
}
