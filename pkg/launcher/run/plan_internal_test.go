package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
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

// TestReadFromKeepsTheErrorOfTheFile checks that an error of the file is not an
// error of the server, also when the server answered. So the launcher does not
// upload the plan again, and the reason does not blame the server.
func TestReadFromKeepsTheErrorOfTheFile(t *testing.T) {
	t.Parallel()

	refused := &session.Error{Status: 400, Code: "", RetryAfter: 0, Supported: ""}

	for name, tc := range map[string]struct {
		file io.Reader
		want []error
		not  error
	}{
		"unreadable": {iotest.ErrReader(errFull), []error{errPlanRead, errFull}, refused},
		"short":      {strings.NewReader("pl"), []error{errPlanRead, io.ErrUnexpectedEOF}, refused},
		"complete":   {strings.NewReader("plan"), []error{refused}, errPlanRead},
	} {
		err := readFrom(tc.file, 4, func(body io.Reader) error {
			// The server refuses the body and does not say why.
			if _, err := io.Copy(io.Discard, body); err != nil && !errors.Is(err, errPlanRead) {
				t.Errorf("%s: the body gives %v, want errPlanRead", name, err)
			}

			return refused
		})

		for _, want := range tc.want {
			if !errors.Is(err, want) {
				t.Errorf("%s: readFrom = %v, want %v", name, err, want)
			}
		}

		if errors.Is(err, tc.not) {
			t.Errorf("%s: readFrom = %v, want no %v", name, err, tc.not)
		}
	}

	err := readFrom(strings.NewReader("plan"), 4, func(io.Reader) error { return nil })
	if err != nil {
		t.Errorf("readFrom with no error = %v, want nil", err)
	}
}

// TestReadFromKeepsTheEndOfThePhase breaks the file of an upload that also ends for
// another reason. The launcher must see that reason: with a lost claim it reports
// nothing more.
func TestReadFromKeepsTheEndOfThePhase(t *testing.T) {
	t.Parallel()

	for _, end := range []error{session.ErrClaimLost, session.ErrPlanStale, context.Canceled} {
		err := readFrom(iotest.ErrReader(errFull), 4, func(body io.Reader) error {
			if _, err := io.Copy(io.Discard, body); err == nil {
				t.Error("the body gives no error")
			}

			return end
		})
		if !errors.Is(err, end) || errors.Is(err, errPlanRead) {
			t.Errorf("readFrom = %v, want %v only", err, end)
		}
	}
}

// TestTheEndOfTheJobWinsOverAPlanFileFault gives a fault of the plan file to a phase
// that already ended for another reason. The reason of the step is that end.
func TestTheEndOfTheJobWinsOverAPlanFileFault(t *testing.T) {
	t.Parallel()

	for want, end := range map[string]func(r *phaseRun){
		claimLostReason: (*phaseRun).markLost,
		canceledReason:  func(r *phaseRun) { r.set(func() { r.canceled = true }) },
	} {
		r := guardRun(t, newGuardTransport(), assignmentOf("job-1", "plan"))
		end(r)

		if got := r.planFailed(t.Context(), storeWork, "plan", errPlanRead); got != want {
			t.Errorf("planFailed = %q, want %q", got, want)
		}
	}
}

// brokenAt is a file whose read fails.
type brokenAt struct{}

func (brokenAt) ReadAt([]byte, int64) (int, error) { return 0, errFull }

// TestHashPlanFileNamesTheRead checks the error of a file that the launcher cannot
// read, or that is shorter than its size: the reason of the step then says that the
// launcher could not read it.
func TestHashPlanFileNamesTheRead(t *testing.T) {
	t.Parallel()

	for name, file := range map[string]io.ReaderAt{"short": strings.NewReader("pl"), "unreadable": brokenAt{}} {
		if sum, err := hashPlanFile(file, 4); !errors.Is(err, errPlanRead) {
			t.Errorf("%s: hashPlanFile = %q, %v, want errPlanRead", name, sum, err)
		}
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

			res, _ := r.execStarted(t.Context(), &step, exec.CommandContext(t.Context(), "true"), log, nil)
			if res.reason != tc.want {
				t.Fatalf("execStarted = %+v, want %q", res, tc.want)
			}
		})
	}
}
