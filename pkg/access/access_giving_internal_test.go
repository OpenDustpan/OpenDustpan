package access

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestGuideListsEachAccessGivingAction keeps the table of the guide equal to
// the actions that protect a group on the installation.
func TestGuideListsEachAccessGivingAction(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("../../docs/guides/principals-and-groups.md")
	if err != nil {
		t.Fatalf("read the guide: %v", err)
	}

	_, rest, found := strings.Cut(string(raw), "| Action | What it gives in every namespace |")
	if !found {
		t.Fatal("the guide has no table of the actions that give access")
	}

	table, _, _ := strings.Cut(rest, "\n\n")
	matches := regexp.MustCompile("(?m)^\\| `([a-z-]+:[a-z-]+)` \\|").FindAllStringSubmatch(table, -1)

	listed := make([]identity.Action, 0, len(matches))
	for _, m := range matches {
		listed = append(listed, identity.Action(m[1]))
	}

	if want := accessGivingActions(); !slices.Equal(listed, want) {
		t.Errorf("the guide lists %v, want %v in the same order", listed, want)
	}
}

// TestAccessGivingRoleIsProtected proves that a role with only one data action
// that gives access is a protected role, so an agent can never hold it.
func TestAccessGivingRoleIsProtected(t *testing.T) {
	t.Parallel()

	for _, action := range accessGivingActions() {
		var role Role

		role.Actions = []identity.Action{identity.ActionNamespaceRead, action}

		if !IsProtectedRole(role) {
			t.Errorf("a role with %q is not protected", action)
		}
	}

	for _, id := range []string{RoleAgentToolsRead, RoleAgentTools} {
		var role Role

		role.Actions = builtInActions(id)

		if len(role.Actions) == 0 || IsProtectedRole(role) {
			t.Errorf("the ceiling role %q has %d actions, protected %t", id, len(role.Actions), IsProtectedRole(role))
		}
	}
}
