package allowlistswitch

import (
	"context"
	"testing"
	"time"
)

// TestFromRefusesStaleAndFutureValues proves that a value that is too old, or
// dated in the future, is not trusted, so the gate reads the switch. It fails
// when the age check is removed. The test builds the value with fixed times,
// so it uses no wall clock.
func TestFromRefusesStaleAndFutureValues(t *testing.T) {
	t.Parallel()

	for name, at := range map[string]time.Time{
		"stale":  time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
		"zero":   {},
		"future": time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := context.WithValue(t.Context(), key{}, value{on: false, at: at})
			if _, ok := From(ctx); ok {
				t.Fatal("From trusted a value that is stale or in the future")
			}
		})
	}

	t.Run("wrong type", func(t *testing.T) {
		t.Parallel()

		ctx := context.WithValue(t.Context(), key{}, false)
		if _, ok := From(ctx); ok {
			t.Fatal("From trusted a value of the wrong type")
		}
	})

	t.Run("missing", func(t *testing.T) {
		t.Parallel()

		if _, ok := From(t.Context()); ok {
			t.Fatal("From trusted a context with no value")
		}
	})

	t.Run("fresh", func(t *testing.T) {
		t.Parallel()

		if v, ok := From(With(t.Context(), true)); !ok || !v.On {
			t.Fatalf("From of a fresh value = %+v, %v, want on and trusted", v, ok)
		}
	})
}
