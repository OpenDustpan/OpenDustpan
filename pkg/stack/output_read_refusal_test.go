package stack_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/pulumijournal"
	"opendustpan.org/opendustpan/pkg/stack"
)

func TestOutputCheckpointRefusesRunningUpdate(t *testing.T) {
	t.Parallel()
	clk := newClock()
	f := newBuildFixture(t, clk, pulumijournal.NewReplayer(clk.Now, ""))
	started := f.startJournaled(t)
	var row stack.Checkpoint
	row.Update, row.StackID, row.Ref = started.Update.ID, f.stackID, f.ref
	if _, err := stack.NewCompletedCheckpoint(&row, &started.Update, true); !errors.Is(err, stack.ErrNoState) {
		t.Fatalf("running update: %v, want no completed state", err)
	}
}

func TestOutputCheckpointAfterInterruptedJournal(t *testing.T) {
	t.Parallel()
	for _, status := range []stack.UpdateStatus{stack.StatusFailed, stack.StatusCanceled} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			clk := newClock()
			f := newBuildFixture(t, clk, pulumijournal.NewReplayer(clk.Now, ""))
			started := f.startJournaled(t)
			ctx := t.Context()
			var err error
			if status == stack.StatusCanceled {
				_, err = f.svc.Cancel(ctx, f.ref, started.Update.ID)
			} else {
				_, err = f.svc.Complete(ctx, f.ref, started.Update.ID, started.Token, status)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := f.svc.OutputCheckpoint(ctx, f.ref)
			if err != nil {
				t.Fatal(err)
			}
			if got.UpdateRunning() || got.StateID() != stack.StateID(f.stackID, started.Update.Version-1) {
				t.Fatalf("after %s: got %s, running %t", status, got.StateID(), got.UpdateRunning())
			}
		})
	}
}
