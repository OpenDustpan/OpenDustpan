package runnerapi

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestMarkValueSteps proves which steps take the values file of the profiles.
func TestMarkValueSteps(t *testing.T) {
	t.Parallel()

	tool, hook := string(job.RoleTool), string(job.RoleHook)

	for _, c := range []struct {
		args, role, tool string
		profiles         int
		want             bool
	}{
		{"tofu plan -input=false", tool, "opentofu", 1, true},
		{"tofu refresh", tool, "opentofu", 1, true},
		{"tofu destroy -auto-approve", tool, "opentofu", 1, true},
		{"tofu apply -auto-approve", tool, "opentofu", 1, true},
		{"tofu apply -input=false plan.tfplan", tool, "opentofu", 1, false},
		{"tofu apply -var a=b -auto-approve", tool, "opentofu", 1, true},
		{"tofu apply --var-file x.tfvars", tool, "opentofu", 1, true},
		{"tofu apply -var a=b plan.tfplan", tool, "opentofu", 1, false},
		{"tofu apply -var=a=b plan.tfplan", tool, "opentofu", 1, false},
		{"tofu init", tool, "opentofu", 1, false},
		{"tofu", tool, "opentofu", 1, false},
		{"sh plan", tool, "opentofu", 1, false},
		{"tofu plan", hook, "opentofu", 1, false},
		{"tofu plan", tool, "pulumi", 1, false},
		{"tofu plan", tool, "opentofu", 0, false},
	} {
		var (
			a protocol.Assignment
			s protocol.Step
		)

		s.Args, s.Role = strings.Fields(c.args), c.role
		a.Tool, a.Steps, a.Profiles = c.tool, []protocol.Step{s}, make([]protocol.AssignmentProfile, c.profiles)

		markValueSteps(&a)

		if got := a.Steps[0].TakesValues; got != c.want {
			t.Errorf("%q of a %s with %d profiles in the role %s: takes values = %t, want %t",
				c.args, c.tool, c.profiles, c.role, got, c.want)
		}
	}
}
