package dustpan

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sourcesvc"
)

// TestSourceSweepSchedule proves that a server that keeps code runs the sweep each 6
// hours, and that a server that keeps none has no schedule for it.
func TestSourceSweepSchedule(t *testing.T) {
	t.Parallel()

	srv := testServer(nil, "a")

	for _, spec := range srv.jobSchedules() {
		if spec.Name == sourcesvc.SweepName {
			t.Error("a server that keeps no code has the schedule of the sweep")
		}
	}

	srv.sourceSweeper = &sourcesvc.Sweeper{}

	schedules, kinds := 0, 0

	for _, spec := range srv.jobSchedules() {
		if spec.Name == sourcesvc.SweepName && spec.Kind == sourcesvc.KindSweep && spec.Interval == 6*time.Hour {
			schedules++
		}
	}

	for _, kind := range srv.jobKinds() {
		if kind.Kind == sourcesvc.KindSweep && len(kind.Steps) == 1 {
			kinds++
		}
	}

	if schedules != 1 || kinds != 1 {
		t.Errorf("the server has %d schedules and %d kinds of the sweep, want one of each", schedules, kinds)
	}
}

// TestSourceSweeperNeedsItsPorts proves that a server that keeps code and cannot delete it
// does not start.
func TestSourceSweeperNeedsItsPorts(t *testing.T) {
	t.Parallel()

	if _, err := sourceSweepPortsOf(defaultSettings()); err == nil {
		t.Error("sourceSweepPortsOf = nil for a store with no ports, want an error")
	}
}
