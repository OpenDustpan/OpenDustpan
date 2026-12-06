package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/maintenance"
)

// TestReplayPlanCoversEveryKind proves that the replay has a plan for each
// journal kind, and none for a kind that is not one. A kind that
// maintenance.Kinds names and the replay lacks would stay in the journal and
// never apply after a restore.
func TestReplayPlanCoversEveryKind(t *testing.T) {
	t.Parallel()

	for _, kind := range maintenance.Kinds() {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			steps, ok := replayPlan(kind)
			if !ok || len(steps) == 0 {
				t.Fatalf("replayPlan has no plan for the kind %q", kind)
			}

			requireNoNilStep(t, kind, steps)
		})
	}

	if _, ok := replayPlan("unknown"); ok {
		t.Fatal("replayPlan has a plan for a kind that is not a journal kind")
	}
}

// requireNoNilStep fails t when a step of the plan of name is nil: a nil step
// would panic when the replay of a restore calls it.
func requireNoNilStep(t *testing.T, name string, steps []replayStep) {
	t.Helper()

	for i, step := range steps {
		if step == nil {
			t.Fatalf("the plan of %q has a nil step at %d", name, i)
		}
	}
}

// TestTempAdminPlanHasNoNilStep checks the plan of the expiry of a temporary
// administrator, which the plan of the kind temp-admin returns.
func TestTempAdminPlanHasNoNilStep(t *testing.T) {
	t.Parallel()

	steps := tempAdminPlan()
	if len(steps) == 0 {
		t.Fatal("tempAdminPlan has no step")
	}

	requireNoNilStep(t, "temp-admin", steps)
}
