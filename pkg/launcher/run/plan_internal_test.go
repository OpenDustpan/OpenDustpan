package run

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/synctest"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errFull is the error of a writer that has no space.
var errFull = errors.New("no space")

// fullWriter is a writer that always fails.
type fullWriter struct{}

func (fullWriter) Write([]byte) (int, error) { return 0, errFull }

// TestWriteToKeepsTheErrorOfTheFile checks that an error of the file is not an
// error of the server, so the launcher does not download the plan again.
func TestWriteToKeepsTheErrorOfTheFile(t *testing.T) {
	t.Parallel()

	read := func(w io.Writer) error {
		if _, err := w.Write([]byte("x")); err != nil {
			return fmt.Errorf("%w: %w", session.ErrUnavailable, err)
		}

		return session.ErrUnavailable
	}

	err := writeTo(fullWriter{}, read)
	if !errors.Is(err, ErrPlanFile) || !errors.Is(err, errFull) || errors.Is(err, session.ErrUnavailable) {
		t.Fatalf("a file with no space: %v, want ErrPlanFile only", err)
	}

	if err = writeTo(io.Discard, read); !errors.Is(err, session.ErrUnavailable) || errors.Is(err, ErrPlanFile) {
		t.Fatalf("a server with no answer: %v, want ErrUnavailable only", err)
	}
}

// TestInterruptibleGivesTheEventBack checks that the wait for a step still sees
// a lost claim that the work before it saw: the renewal loop ends after the
// loss and signals no second time.
func TestInterruptibleGivesTheEventBack(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := new(phaseRun)
		r.events, r.cfg = make(chan struct{}, 1), new(Config)

		work, end := r.interruptible(t.Context())

		// The work waits for an event, so it takes the one event of the loss.
		synctest.Wait()
		r.markLost()
		<-work.Done()
		end()

		select {
		case <-r.events:
		default:
			t.Fatal("the lost claim has no event for the next wait")
		}
	})
}

// TestAClaimLostBeforeThePlanReadStartsNothing loses the claim when the step
// begins. The launcher then neither reads the plan nor starts the program: the
// transport of the test streams no plan part, so a read has another reason.
func TestAClaimLostBeforeThePlanReadStartsNothing(t *testing.T) {
	t.Parallel()

	a := assignmentOf("job-1", "apply")
	a.Plan = &protocol.Plan{ID: "pln-1", Parts: nil, ApplyPath: "tfplan"}

	tr := newGuardTransport()
	r := guardRun(t, tr, a)
	tr.begin = r.markLost
	r.start = func(*exec.Cmd) error {
		t.Error("the program started after the claim was lost")

		return errFull
	}

	step := stepOf()
	if res := r.freshStep(t.Context(), &step); res.reason != claimLostReason {
		t.Fatalf("freshStep = %+v, want the lost claim", res)
	}
}

// TestRefusePlanChecksTheClaimAfterTheRead calls refusePlan with the correct plan
// in the checkout. It refuses the step only when the claim is lost.
func TestRefusePlanChecksTheClaimAfterTheRead(t *testing.T) {
	t.Parallel()

	const content = "plan"

	for _, lost := range []bool{true, false} {
		t.Run(fmt.Sprintf("lost %t", lost), func(t *testing.T) {
			t.Parallel()

			hash := sha256.Sum256([]byte(content))
			a := assignmentOf("job-1", "apply")
			a.Plan = &protocol.Plan{ID: "pln-1", ApplyPath: "tfplan", Parts: []protocol.PlanPart{
				{Kind: "plan-apply", Size: int64(len(content)), SHA256: hex.EncodeToString(hash[:])},
			}}

			r := guardRun(t, newGuardTransport(), a)
			if err := os.WriteFile(filepath.Join(r.checkout, "tfplan"), []byte(content), 0o600); err != nil {
				t.Fatalf("write the plan: %v", err)
			}

			if lost {
				r.markLost()
			}

			step := stepOf()

			var log launcher.Masker

			res, refused := r.refusePlan(t.Context(), &step, log)
			if refused != lost || (lost && res.reason != claimLostReason) {
				t.Fatalf("refusePlan = %+v, %t; want refused %t", res, refused, lost)
			}
		})
	}
}

// TestNoStartAfterTheLastCheck calls the start of the process directly, as if
// the checks before it passed and the claim ended after them.
func TestNoStartAfterTheLastCheck(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		end  func(r *phaseRun)
		want string
	}{
		{"lost claim", (*phaseRun).markLost, claimLostReason},
		{"cancel", func(r *phaseRun) { r.set(func() { r.canceled = true }) }, canceledReason},
		{"stop signal", func(r *phaseRun) {
			stop := make(chan struct{})
			close(stop)
			r.cfg.Stop = stop
		}, stopReason},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
			r.start = func(*exec.Cmd) error {
				t.Error("the program started")

				return errFull
			}

			tc.end(r)

			step := stepOf()

			var log launcher.Masker

			res := r.execStarted(t.Context(), &step, exec.CommandContext(t.Context(), "true"), log, nil)
			if res.reason != tc.want {
				t.Fatalf("execStarted = %+v, want %q", res, tc.want)
			}
		})
	}
}
