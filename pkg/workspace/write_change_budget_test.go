package workspace_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestReadWriteChangeChargesTheBudget proves that the read of the current
// state for the change of a write charges the body budget of the context
// before it holds the bytes. A budget that is full refuses the read with
// ErrBusy, a budget that can never hold the state with ErrBudgetTooSmall, and
// no change is given.
func TestReadWriteChangeChargesTheBudget(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		budget *stubBudget
		want   error
	}{
		{"a full budget", newRefuseBudget(0), workspace.ErrBusy},
		{"a budget that can never hold the state", newTooSmallBudget(0, 1), workspace.ErrBudgetTooSmall},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newRollbackFixture(t)
			pushStates(t, f, stateAB)

			got, err := f.svc.ReadWriteChange(workspace.WithBudget(t.Context(), tc.budget), f.ws.ID, []byte(stateA))
			if !errors.Is(err, tc.want) {
				t.Fatalf("ReadWriteChange() = %v, want %v", err, tc.want)
			}

			if got.Current != "" || got.Resources != 0 || got.Removed != nil {
				t.Fatalf("change = %+v, want none", got)
			}
		})
	}
}

// TestReadWriteChangeHoldsTheCurrentStateInTheBudget proves that a budget
// that holds the current state gives the change, and holds the bytes of the
// current state.
func TestReadWriteChangeHoldsTheCurrentStateInTheBudget(t *testing.T) {
	t.Parallel()

	f := newRollbackFixture(t)
	pushStates(t, f, stateAB)

	budget := newAcceptBudget()

	got, err := f.svc.ReadWriteChange(workspace.WithBudget(t.Context(), budget), f.ws.ID, []byte(stateA))
	if err != nil || got.Resources != 1 {
		t.Fatalf("ReadWriteChange() = %+v, %v, want the change", got, err)
	}

	if budget.Held() <= 0 {
		t.Fatalf("budget holds %d bytes, want the bytes of the current state", budget.Held())
	}
}
