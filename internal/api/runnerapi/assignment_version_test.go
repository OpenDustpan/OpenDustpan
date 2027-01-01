package runnerapi_test

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// assignmentFields lists the JSON fields of protocol.Assignment of each
// assignment version. A field that an older launcher must honor adds a row for
// a new version. runner.AssignmentVersion rises to that version when the
// launcher honors its fields. The proxy session has its own message,
// protocol.ProxyAssignment, so it adds no field here.
func assignmentFields() map[int][]string {
	return map[int][]string{
		1: {
			"namespace", "unit", "tool", "job", "phase", "sweep", "serverURL", "source", "steps", "plan",
			"gitCredentials", "gitHelper", "profile",
		},
		2: {
			"namespace", "unit", "tool", "job", "phase", "sweep", "serverURL", "source", "steps", "timeLimit",
			"plan", "gitCredentials", "gitHelper", "profile",
		},
		3: {
			"namespace", "unit", "tool", "job", "phase", "sweep", "serverURL", "source", "steps", "timeLimit",
			"plan", "gitCredentials", "gitHelper", "profile", "profiles",
		},
		runner.FileSetAssignmentVersion: {
			"namespace", "unit", "tool", "job", "phase", "sweep", "serverURL", "source", "fileSet", "variables",
			"steps", "timeLimit", "plan", "gitCredentials", "gitHelper", "profile", "profiles",
		},
	}
}

// TestAssignmentVersionFields checks that the fields of protocol.Assignment
// are the fields of the row of the highest version, and that this release does
// not claim an assignment with a file set or variables, which its launcher
// refuses.
func TestAssignmentVersionFields(t *testing.T) {
	t.Parallel()

	rows := assignmentFields()
	highest := slices.Max(slices.Collect(maps.Keys(rows)))
	want := rows[highest]

	if runner.AssignmentVersion != 3 || runner.AssignmentVersion >= runner.FileSetAssignmentVersion {
		t.Errorf("runner.AssignmentVersion = %d, want 3: the launcher refuses the fields of version %d",
			runner.AssignmentVersion, runner.FileSetAssignmentVersion)
	}

	fields := reflect.VisibleFields(reflect.TypeFor[protocol.Assignment]())
	got := make([]string, 0, len(fields))

	for _, f := range fields {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		got = append(got, name)
	}

	if !slices.Equal(got, want) {
		t.Errorf("fields of protocol.Assignment = %v, want %v of version %d", got, want, highest)
	}
}
