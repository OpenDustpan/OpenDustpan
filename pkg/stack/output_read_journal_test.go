package stack_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/pulumijournal"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/stack"
)

func TestOutputReadDuringJournaledUpdateUsesLastCheckpoint(t *testing.T) {
	t.Parallel()
	clk := newClock()
	f := newBuildFixture(t, clk, pulumijournal.NewReplayer(clk.Now, ""))
	ctx := t.Context()
	saved, err := f.svc.Import(ctx, f.ref, "alice", stack.CheckpointInput{
		Deployment: rootDeployment(`{"region":"west"}`), SchemaVersion: 3, Features: nil, Sequence: 0, Invalid: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, running := range []bool{false, true} {
		if running {
			f.startJournaled(t)
		}
		got, err := f.svc.OutputCheckpoint(ctx, f.ref)
		if err != nil {
			t.Fatal(err)
		}
		if got.StateID() != stack.StateID(f.stackID, saved.Version) || got.UpdateRunning() != running {
			t.Fatalf(
				"state %s, running %t, want version %d, running %t",
				got.StateID(),
				got.UpdateRunning(),
				saved.Version,
				running,
			)
		}
		outputs, err := got.Outputs(ctx)
		if err != nil || len(outputs) != 1 || outputs[0].Name != "region" || string(outputs[0].Value) != `"west"` {
			t.Fatalf("completed outputs = %+v, %v", outputs, err)
		}
	}
}

func TestOutputReadPinsVersionAcrossCompletion(t *testing.T) {
	t.Parallel()
	f := newUpdates(t)
	saveFirstCheckpoint(t, f)
	ctx := t.Context()
	unit, err := identity.UnitObject("pulumi", f.ref.Namespace, "web/dev")
	if err != nil {
		t.Fatal(err)
	}
	unit = unit.WithUnitID("stk-test")
	states := recreatingStates(t, f, 100)
	next := f.started(t, stack.KindUpdate)
	state, running, err := states.LatestOutput(ctx, unit)
	if err != nil || !running || state.ID != stack.StateID("stk-test", 1) {
		t.Fatalf("before completion: %v %t %v", state, running, err)
	}

	input := checkpoint(1, envelope(string(rootDeployment(`{"url":"next"}`))))
	if err = f.svc.SaveCheckpoint(ctx, f.ref, next.Update.ID, next.Token, input); err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.Complete(ctx, f.ref, next.Update.ID, next.Token, stack.StatusSucceeded); err != nil {
		t.Fatal(err)
	}

	got, err := states.PinnedOutputs(ctx, unit, state.ID)
	if err != nil || len(got) != 1 || string(got[0].Value) != `"u"` {
		t.Fatalf("pinned: %+v, %v", got, err)
	}
	if _, err = states.Outputs(ctx, unit, state.ID); !errors.Is(err, outputshare.ErrStateMoved) {
		t.Fatalf("fresh read of old state: %v", err)
	}
}

func TestOutputReadRejectsInvalidPins(t *testing.T) {
	t.Parallel()
	f := newUpdates(t)
	saveFirstCheckpoint(t, f)
	ctx := t.Context()
	unit, err := identity.UnitObject("pulumi", f.ref.Namespace, "web/dev")
	if err != nil {
		t.Fatal(err)
	}
	unit = unit.WithUnitID("stk-test")
	states := recreatingStates(t, f, 100)
	for _, id := range []string{"", "stk-other:1", "stk-test:01", "stk-test:0", "stk-test:-1", "stk-test:1:2"} {
		if _, err = states.PinnedOutputs(ctx, unit, id); !errors.Is(err, outputshare.ErrStateMoved) {
			t.Fatalf("pin %q: %v", id, err)
		}
	}
}

// TestOutputReadRestartsMidJournal constructs a new service over the stored
// rows and blobs without a journal replayer.
func TestOutputReadRestartsMidJournal(t *testing.T) {
	t.Parallel()
	clk := newClock()
	f := newBuildFixture(t, clk, pulumijournal.NewReplayer(clk.Now, ""))
	started := f.startJournaled(t)
	cfg := f.config
	cfg.Journal = nil
	cfg.Replayer = nil
	restarted, err := stack.NewUpdates(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cp, err := restarted.OutputCheckpoint(t.Context(), f.ref)
	if err != nil {
		t.Fatal(err)
	}
	if !cp.UpdateRunning() || cp.StateID() != stack.StateID(f.stackID, started.Update.Version-1) {
		t.Fatalf("restart: %s running %t", cp.StateID(), cp.UpdateRunning())
	}
}
