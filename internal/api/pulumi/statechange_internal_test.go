package pulumi

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/stackchange"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/stack"
)

// TestGateChangeNamesTheCause proves that a state above a bound is a limit,
// that any other fault is not, and that no failed read gives a change.
func TestGateChangeNamesTheCause(t *testing.T) {
	t.Parallel()

	var change stackchange.Change

	change.Current, change.Resources, change.Removed = "a", 1, []string{"urn:b"}

	for cause, limit := range map[error]bool{
		stack.ErrStateBound: true, stackchange.ErrTooManyResources: true, stackchange.ErrUnreadable: false,
	} {
		got, err := gateChange(change, cause)
		if got != nil || !errors.Is(err, cause) || errors.Is(err, gate.ErrLimit) != limit {
			t.Errorf("gateChange(%v) = %+v, %v, want no change and a limit %v", cause, got, err, limit)
		}
	}
}

// TestAnUnreadChangeIsNeverAdmitted gives the last check the answer of a guard
// that lets a write pass whose state the server did not read.
func TestAnUnreadChangeIsNeverAdmitted(t *testing.T) {
	t.Parallel()

	var change stackchange.Change

	got, err := admittedRead("gdr-a", change, stackchange.ErrUnreadable)
	if !errors.Is(err, gate.ErrUnavailable) || got.change != nil || got.record != "" {
		t.Errorf("admittedRead of a failed read = %+v, %v, want nothing and ErrUnavailable", got, err)
	}

	if got, err = admittedRead("gdr-a", change, nil); err != nil || got.change == nil || got.record != "gdr-a" {
		t.Errorf("admittedRead = %+v, %v, want the change and its record", got, err)
	}
}
