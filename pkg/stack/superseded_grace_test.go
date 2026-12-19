package stack_test

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/stack"
)

// errGraceRead reports a settings read that failed.
var errGraceRead = errors.New("the settings read failed")

// hostileGraceValues are values of the grace setting that the parse and the
// check of the declaration refuse.
func hostileGraceValues() []string {
	return []string{
		"", "0", "-60", "59", "10081", "60.0", "6e1", " 60", "60 ", "+60", "060", "0x3c",
		"abc", "9999999999999999999999", "60\n", "60\x00",
	}
}

// TestParseSupersededGraceRefusesHostileValues sends each hostile value
// straight to the parse and to the check of the declaration.
func TestParseSupersededGraceRefusesHostileValues(t *testing.T) {
	t.Parallel()

	decls := stack.SupersededGraceDeclarations()
	if len(decls) != 1 || decls[0].Check == nil {
		t.Fatalf("declarations = %+v, want one with a check", decls)
	}

	for _, value := range hostileGraceValues() {
		if _, err := stack.ParseSupersededGrace(value); !errors.Is(err, stack.ErrSupersededGrace) {
			t.Errorf("ParseSupersededGrace(%q) = %v, want ErrSupersededGrace", value, err)
		}

		if err := decls[0].Check(value); !errors.Is(err, stack.ErrSupersededGrace) {
			t.Errorf("Check(%q) = %v, want ErrSupersededGrace", value, err)
		}
	}

	for minutes, want := range map[int]time.Duration{
		stack.MinSupersededGraceMinutes: time.Hour,
		stack.MaxSupersededGraceMinutes: 7 * 24 * time.Hour,
	} {
		if got, err := stack.ParseSupersededGrace(strconv.Itoa(minutes)); err != nil || got != want {
			t.Errorf("ParseSupersededGrace(%d) = %s, %v; want %s", minutes, got, err, want)
		}
	}

	if decls[0].Default != strconv.Itoa(stack.DefaultSupersededGraceMinutes) || !decls[0].Database {
		t.Errorf("declaration = %+v, want the default %d in the database layer", decls[0],
			stack.DefaultSupersededGraceMinutes)
	}
}

// TestSupersededGraceShorterReducesSecurity checks that a shorter grace, or
// a value that does not parse, counts as weaker.
func TestSupersededGraceShorterReducesSecurity(t *testing.T) {
	t.Parallel()

	reduces := stack.SupersededGraceDeclarations()[0].ReducesSecurity

	for _, tc := range []struct {
		old, next string
		want      bool
	}{
		{"120", "60", true},
		{"60", "120", false},
		{"120", "120", false},
		{"120", "abc", true},
		{"abc", "120", true},
	} {
		if got := reduces(tc.old, tc.next); got != tc.want {
			t.Errorf("ReducesSecurity(%q, %q) = %v, want %v", tc.old, tc.next, got, tc.want)
		}
	}
}

// graceOf returns a reader that answers grace and err.
func graceOf(grace time.Duration, err error) func(context.Context) (time.Duration, error) {
	return func(context.Context) (time.Duration, error) { return grace, err }
}

// newGraceUpdates returns the fixture with grace as the reader of the grace
// period.
func newGraceUpdates(t *testing.T, grace func(context.Context) (time.Duration, error)) updatesFixture {
	t.Helper()

	return newUpdatesFull(t, newClock(), nil, nil,
		updatesFixtureOptions{guard: blobguardtest.None{}, wait: nil, wrap: nil, grace: grace})
}

// TestSupersededSweepRefusesHostileGrace sends a failed read and grace
// periods outside the bounds straight to the sweep, as if the check of the
// setting had not run. The sweep deletes nothing and keeps the mark.
func TestSupersededSweepRefusesHostileGrace(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		grace func(context.Context) (time.Duration, error)
		want  error
	}{
		{"a failed read", graceOf(0, errGraceRead), errGraceRead},
		{"no grace", graceOf(0, nil), stack.ErrSupersededGrace},
		{"a negative grace", graceOf(-time.Hour, nil), stack.ErrSupersededGrace},
		{"a grace below the floor", graceOf(time.Hour-time.Nanosecond, nil), stack.ErrSupersededGrace},
		{"a grace above the ceiling", graceOf(7*24*time.Hour+time.Minute, nil), stack.ErrSupersededGrace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newGraceUpdates(t, tc.grace)
			_, mark := saveTwoCheckpoints(t, f)
			f.clock.Advance(30 * 24 * time.Hour)

			res, err := f.svc.SweepSuperseded(t.Context())
			if !errors.Is(err, tc.want) {
				t.Fatalf("sweep with %s = %+v, %v; want %v", tc.name, res, err, tc.want)
			}

			requireBlobStored(t, f, mark.Key, "with "+tc.name)

			if got := marksOf(t, f); len(got) != 1 || got[0].Key != mark.Key {
				t.Fatalf("marks with %s = %+v, want the mark of %q", tc.name, got, mark.Key)
			}
		})
	}
}

// TestSupersededSweepAppliesTheGraceSetting proves that the sweep keeps a
// mark that is older than the default grace but younger than the grace of
// the setting, and deletes it once it is older than that grace.
func TestSupersededSweepAppliesTheGraceSetting(t *testing.T) {
	t.Parallel()

	f := newGraceUpdates(t, graceOf(3*time.Hour, nil))
	_, mark := saveTwoCheckpoints(t, f)

	f.clock.Advance(2 * time.Hour)

	res, err := f.svc.SweepSuperseded(t.Context())
	requireSweepResult(t, res, err, stack.SupersededSweepResult{Deleted: 0, DeletedBytes: 0, Kept: 0, Failed: 0},
		"inside the grace of the setting")
	requireBlobStored(t, f, mark.Key, "inside the grace of the setting")

	f.clock.Advance(2 * time.Hour)

	res, err = f.svc.SweepSuperseded(t.Context())
	requireSweepResult(t, res, err,
		stack.SupersededSweepResult{Deleted: 1, DeletedBytes: mark.Size, Kept: 0, Failed: 0},
		"after the grace of the setting")
	requireBlobGone(t, f, mark.Key, "after the grace of the setting")
}
