package runnerapi

import (
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// assignmentProfiles returns the profiles of a job in the wire form of the
// assignment.
func assignmentProfiles(pins []job.ProfilePin) []protocol.AssignmentProfile {
	if len(pins) == 0 {
		return nil
	}

	out := make([]protocol.AssignmentProfile, 0, len(pins))

	for _, pin := range pins {
		root := pin.Params().Root
		out = append(out, protocol.AssignmentProfile{Name: root.Name, Revision: int64(root.Revision)})
	}

	return out
}

// markValueSteps marks the steps of a that take the values file of the profiles.
// An assignment with no profile has none.
func markValueSteps(a *protocol.Assignment) {
	if len(a.Profiles) == 0 || a.Tool != string(launcher.ToolOpenTofu) {
		return
	}

	for i := range a.Steps {
		s := &a.Steps[i]
		s.TakesValues = s.Role == string(job.RoleTool) && launcher.TakesValues(s.Args) && !namesPlan(s.Args)
	}
}

// namesPlan reports whether args is an apply with an argument that is no flag, so
// that OpenTofu reads it as a saved plan. A saved plan holds its values, and
// OpenTofu refuses other ones. The value of a flag after a space counts as such an
// argument too.
func namesPlan(args []string) bool {
	return args[1] == "apply" && slices.ContainsFunc(args[2:], func(a string) bool { return !strings.HasPrefix(a, "-") })
}
