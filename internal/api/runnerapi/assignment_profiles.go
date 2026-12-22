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

// flagsWithValue are the flags of an apply whose value can be the next argument.
func flagsWithValue() []string {
	return []string{
		"var", "var-file", "target", "target-file", "exclude", "exclude-file", "replace", "state", "state-out",
		"backup", "parallelism", "lock-timeout", "json-into", "deprecation",
	}
}

// namesPlan reports whether args is an apply with an argument that is no flag and
// no value of one, so that OpenTofu reads it as a saved plan. A saved plan holds
// its values, and OpenTofu refuses other ones.
func namesPlan(args []string) bool {
	if args[1] != "apply" {
		return false
	}

	for i := 2; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") {
			return true
		}

		if slices.Contains(flagsWithValue(), strings.TrimPrefix(strings.TrimPrefix(args[i], "-"), "-")) {
			i++
		}
	}

	return false
}
