package run

import (
	"errors"
	"fmt"
	"io"
	"testing"
	"testing/synctest"

	"opendustpan.org/opendustpan/pkg/launcher/session"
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
