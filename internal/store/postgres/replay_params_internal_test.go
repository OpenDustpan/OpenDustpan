package postgres

import (
	"regexp"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/maintenance"
)

// replayPlaceholder matches a numbered parameter of a replay statement.
var replayPlaceholder = regexp.MustCompile(`\$(\d+)`)

// TestReplayStepArgsMatchPlaceholders proves that each replay statement gets
// exactly the parameters that it names: the count of the arguments is the
// count of the distinct placeholders, and each number from 1 to that count is
// used. A driver with strict binding refuses an extra argument, and an unused
// argument can hide a clause that the statement lacks.
func TestReplayStepArgsMatchPlaceholders(t *testing.T) {
	t.Parallel()

	r := maintenance.Revocation{
		ID:        1,
		Kind:      maintenance.RevokedRunner,
		Target:    "target",
		EndReason: "reason",
		Actor:     "actor",
		Object:    "object",
		At:        time.UnixMilli(1),
	}

	for name, steps := range replayPlans(t) {
		for i, step := range steps {
			args, err := step.args(r)
			if err != nil {
				t.Fatalf("%s step %d: %v", name, i, err)
			}

			checkPlaceholders(t, name, i, step.sql, len(args))
		}
	}
}

// TestReplayStepWithoutParamsFails proves that a step that names no parameter
// set fails closed instead of getting a default list.
func TestReplayStepWithoutParamsFails(t *testing.T) {
	t.Parallel()

	step := replayStep{sql: "SELECT 1", params: paramsUnset}

	_, err := step.args(maintenance.Revocation{
		ID:        1,
		Kind:      maintenance.RevokedRunner,
		Target:    "target",
		EndReason: "",
		Actor:     "actor",
		Object:    "",
		At:        time.UnixMilli(1),
	})
	if err == nil {
		t.Fatal("a step with no parameter set got arguments")
	}
}

// replayPlans returns the replay plan of each journal kind and of the expiry
// of a temporary administrator, by name.
func replayPlans(t *testing.T) map[string][]replayStep {
	t.Helper()

	plans := map[string][]replayStep{"temp-admin": tempAdminPlan("live")}

	for _, kind := range maintenance.Kinds() {
		steps, ok := replayPlan("live", kind)
		if !ok {
			t.Fatalf("replayPlan has no plan for the kind %q", kind)
		}

		plans[kind] = steps
	}

	return plans
}

// checkPlaceholders fails t unless the statement uses exactly the
// placeholders 1 to n.
func checkPlaceholders(t *testing.T, name string, i int, sql string, n int) {
	t.Helper()

	used := map[int]bool{}

	for _, m := range replayPlaceholder.FindAllStringSubmatch(sql, -1) {
		v, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatalf("%s step %d: placeholder %q: %v", name, i, m[0], err)
		}

		used[v] = true
	}

	if len(used) != n {
		t.Errorf("%s step %d: %d placeholders, %d arguments", name, i, len(used), n)
	}

	for v := 1; v <= n; v++ {
		if !used[v] {
			t.Errorf("%s step %d: argument %d is not used by the statement", name, i, v)
		}
	}
}
