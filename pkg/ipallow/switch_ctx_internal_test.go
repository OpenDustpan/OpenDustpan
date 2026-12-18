package ipallow

import (
	"context"
	"testing"
	"time"
)

// TestSwitchFromRefusesStaleAndFutureValues proves that a value that is too
// old, or dated in the future, is not trusted, so the gate reads the switch.
// It fails when the age check is removed. The test builds the value with fixed
// times, so it uses no wall clock.
func TestSwitchFromRefusesStaleAndFutureValues(t *testing.T) {
	t.Parallel()

	for name, at := range map[string]time.Time{
		"stale":  time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
		"zero":   {},
		"future": time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := context.WithValue(t.Context(), switchKey{}, switchValue{on: false, at: at})
			if _, ok := switchFrom(ctx); ok {
				t.Fatal("switchFrom trusted a value that is stale or in the future")
			}
		})
	}

	t.Run("fresh", func(t *testing.T) {
		t.Parallel()

		if v, ok := switchFrom(WithSwitch(t.Context(), true)); !ok || !v.on {
			t.Fatalf("switchFrom of a fresh value = %+v, %v, want on and trusted", v, ok)
		}
	})
}
