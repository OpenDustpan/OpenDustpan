package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// displayRun returns a run whose phase has a readable plan of a program, and the kept
// output of that program.
func displayRun(t *testing.T) (*phaseRun, keptOutputs) {
	t.Helper()

	a := assignmentOf("", "")
	a.Steps = []protocol.Step{
		{
			Name:             "plan",
			Role:             "tool",
			Args:             []string{"true"},
			Env:              nil,
			Dir:              "",
			Timeout:          0,
			AllowFailure:     false,
			ChangesResources: false,
			TakesValues:      false,
			Outputs: []protocol.Output{
				{Kind: "plan-display", Path: "", Args: []string{"cat"}, Needed: false, StandardOutput: false},
			},
			CountResources: false,
		},
	}

	r := guardRun(t, newGuardTransport(), a)

	k, err := newKeptOutput(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	if err := k.readFrom(strings.NewReader("a plan")); err != nil {
		t.Fatal(err)
	}

	kept := keptOutputs{"plan-display": k}
	t.Cleanup(kept.close)

	return r, kept
}

// TestARestartStoresNoReadablePlan proves that a launcher that lost the secrets of a
// profile refuses the readable plan, and does not upload it with no marks.
//
// Guard under test: masksLost in markDisplay. refuseStep refuses a hook step before it.
func TestARestartStoresNoReadablePlan(t *testing.T) {
	t.Parallel()

	r, kept := displayRun(t)
	r.masksLost = true

	if err := r.markDisplay(t.Context(), kept); !errors.Is(err, errPlanRefused) ||
		!strings.Contains(fmt.Sprint(err), "start a new job") {
		t.Fatalf("markDisplay = %v, want a refusal", err)
	}
}

// TestACancelDuringTheMarksIsNoRefusal proves that a cancel keeps its own reason.
func TestACancelDuringTheMarksIsNoRefusal(t *testing.T) {
	t.Parallel()

	r, kept := displayRun(t)
	r.profileMasks = [][]byte{[]byte("s3cret")}

	ctx, cancel := context.WithCancel(t.Context())
	r.cfg.MarkPlan = func(ctx context.Context, _ string, _ io.Reader, _ [][]byte) ([]byte, error) {
		cancel()

		return nil, ctx.Err()
	}

	if err := r.markDisplay(ctx, kept); !errors.Is(err, context.Canceled) || errors.Is(err, errPlanRefused) {
		t.Fatalf("markDisplay = %v, want context.Canceled", err)
	}
}
