package access_test

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// guidePath is the guide that lists the sensitive actions for users.
const guidePath = "../../docs/guides/principals-and-groups.md"

// TestGuideListsEachSensitiveAction proves that the table of sensitive
// actions in the guide holds each action of SensitiveActions and no other,
// and that the guide names each read-only server action. A new sensitive
// action fails this test until the guide lists it.
func TestGuideListsEachSensitiveAction(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(guidePath)
	if err != nil {
		t.Fatalf("read the guide: %v", err)
	}

	guide := string(raw)

	start := strings.Index(guide, "| Action | Why it is sensitive |")
	if start < 0 {
		t.Fatal("the guide has no table of sensitive actions")
	}

	table, _, _ := strings.Cut(guide[start:], "\n\n")
	row := regexp.MustCompile("(?m)^\\| `([a-z-]+:[a-z-]+)` \\|")

	matches := row.FindAllStringSubmatch(table, -1)

	listed := make([]identity.Action, 0, len(matches))
	for _, m := range matches {
		listed = append(listed, identity.Action(m[1]))
	}

	want := access.SensitiveActions()
	if !slices.Equal(listed, want) {
		t.Errorf("the guide lists the sensitive actions %v, want %v in the same order", listed, want)
	}

	for _, action := range readOnlyServer() {
		if !strings.Contains(guide, "`"+string(action)+"`") {
			t.Errorf("the guide does not name the read-only server action %q", action)
		}
	}
}

// TestDocsNameEachReadOnlyDataAction proves that the guide names the data actions of the roles viewer and auditor,
// which do
// not protect a group. The conformance suite proves that the protected check
// uses the same actions.
func TestDocsNameEachReadOnlyDataAction(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(guidePath)
	if err != nil {
		t.Fatalf("read the guide: %v", err)
	}

	_, list, found := strings.Cut(string(raw), "These data actions on the installation do not protect a group:\n")
	if !found {
		t.Fatal("the guide has no list of the data actions that do not protect a group")
	}

	list, _, _ = strings.Cut(strings.TrimPrefix(list, "\n"), "\n\n")

	names := regexp.MustCompile("`([a-z-]+:[a-z-]+)`").FindAllStringSubmatch(list, -1)

	listed := make([]identity.Action, 0, len(names))
	for _, m := range names {
		listed = append(listed, identity.Action(m[1]))
	}

	viewer, okViewer := access.BuiltInRole(access.RoleViewer)
	auditor, okAuditor := access.BuiltInRole(access.RoleAuditor)

	if !okViewer || !okAuditor {
		t.Fatalf("built-in roles viewer %t and auditor %t, want both", okViewer, okAuditor)
	}

	var want []identity.Action

	for _, action := range access.Actions(access.FamilyData) {
		if viewer.Has(action) || auditor.Has(action) {
			want = append(want, action)
		}
	}

	if !slices.Equal(listed, want) {
		t.Errorf("the guide lists %v, want %v in the same order", listed, want)
	}
}
