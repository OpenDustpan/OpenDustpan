package procwalk_test

import (
	"errors"
	"io/fs"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/procwalk"
)

// fakeSys is a fake of the system calls of the walk. It records each call.
type fakeSys struct {
	// starts holds the start times that StartTime gives in turn. The walk
	// reads the start time once, after the open. The caller read the first
	// time in its scan and passes it to Kill.
	starts    []uint64
	startErr  error
	openErr   error
	signalErr error

	startReads int
	opens      int
	signals    []syscall.Signal
	closes     int
	// kills counts the calls of kill(2). The walk must never make one.
	kills int
}

func (f *fakeSys) StartTime(int) (uint64, error) {
	i := f.startReads
	f.startReads++

	if f.startErr != nil {
		return 0, f.startErr
	}

	if i >= len(f.starts) {
		i = len(f.starts) - 1
	}

	return f.starts[i], nil
}

func (f *fakeSys) Open(int) (procwalk.Pidfd, error) {
	f.opens++

	if f.openErr != nil {
		return procwalk.Pidfd{Signal: nil, Close: nil}, f.openErr
	}

	return procwalk.Pidfd{
		Signal: func(sig syscall.Signal) error {
			f.signals = append(f.signals, sig)

			return f.signalErr
		},
		Close: func() error {
			f.closes++

			return nil
		},
	}, nil
}

// newFake returns a fake that gives the start times starts.
func newFake(starts ...uint64) *fakeSys {
	return &fakeSys{
		starts: starts, startErr: nil, openErr: nil, signalErr: nil,
		startReads: 0, opens: 0, signals: nil, closes: 0, kills: 0,
	}
}

// TestSweepWalkRefusesAReusedPID gives a process whose start time changes
// between the scan and the open. The walk must send no signal.
//
// Removal test: remove the second read of the start time, and the fake
// records a signal to the new process 77.
func TestSweepWalkRefusesAReusedPID(t *testing.T) {
	t.Parallel()

	sys := newFake(2000)
	w := procwalk.New(sys)

	// The scan saw start time 1000. After the open, the stat file says 2000.
	err := w.Kill(77, 1000)
	if !errors.Is(err, procwalk.ErrIdentity) {
		t.Fatalf("Kill of a reused pid = %v, want ErrIdentity", err)
	}

	if len(sys.signals) != 0 {
		t.Fatalf("pidfd_send_signal calls = %v, want none", sys.signals)
	}

	if sys.closes != sys.opens {
		t.Fatalf("closed %d of %d descriptors, want all", sys.closes, sys.opens)
	}
}

// TestSweepWalkRefusesAGoneProcess gives a process whose stat file is gone
// after the open. The walk must send no signal.
func TestSweepWalkRefusesAGoneProcess(t *testing.T) {
	t.Parallel()

	sys := newFake(1000)
	sys.startErr = fs.ErrNotExist
	w := procwalk.New(sys)

	err := w.Kill(77, 1000)
	if !errors.Is(err, procwalk.ErrGone) {
		t.Fatalf("Kill of a gone process = %v, want ErrGone", err)
	}

	if len(sys.signals) != 0 {
		t.Fatalf("pidfd_send_signal calls = %v, want none", sys.signals)
	}

	if sys.closes != sys.opens {
		t.Fatalf("closed %d of %d descriptors, want all", sys.closes, sys.opens)
	}
}

// TestSweepWalkRefusesAnOpenThatFails gives a pidfd_open that fails with
// ESRCH (gone) and one that fails with EPERM (not gone, not allowed).
func TestSweepWalkRefusesAnOpenThatFails(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want error
	}{
		{name: "gone", err: syscall.ESRCH, want: procwalk.ErrGone},
		{name: "not allowed", err: syscall.EPERM, want: syscall.EPERM},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sys := newFake(1000)
			sys.openErr = tc.err

			err := procwalk.New(sys).Kill(77, 1000)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Kill = %v, want %v", err, tc.want)
			}

			if len(sys.signals) != 0 {
				t.Fatalf("pidfd_send_signal calls = %v, want none", sys.signals)
			}
		})
	}
}

// TestSweepWalkSignalsThroughThePidfd gives a stable target. The walk sends
// one SIGKILL through the descriptor and calls no kill.
func TestSweepWalkSignalsThroughThePidfd(t *testing.T) {
	t.Parallel()

	sys := newFake(1000)
	w := procwalk.New(sys)

	if err := w.Kill(77, 1000); err != nil {
		t.Fatalf("Kill of a stable target: %v", err)
	}

	if len(sys.signals) != 1 || sys.signals[0] != syscall.SIGKILL {
		t.Fatalf("pidfd_send_signal calls = %v, want one SIGKILL", sys.signals)
	}

	if sys.kills != 0 {
		t.Fatalf("kill calls = %d, want none", sys.kills)
	}

	if sys.closes != sys.opens {
		t.Fatalf("closed %d of %d descriptors, want all", sys.closes, sys.opens)
	}
}

// TestSweepWalkRefusesABadPID gives a pid that no process has. The walk must
// not open a descriptor.
func TestSweepWalkRefusesABadPID(t *testing.T) {
	t.Parallel()

	for _, pid := range []int{0, -1, -77} {
		sys := newFake(1000)

		// Defense in depth: the caller checks the name of the entry too;
		// this check stays so that a new caller cannot pass 0 or -1.
		err := procwalk.New(sys).Kill(pid, 1000)
		if !errors.Is(err, procwalk.ErrBadPID) {
			t.Fatalf("Kill(%d) = %v, want ErrBadPID", pid, err)
		}

		if sys.opens != 0 || len(sys.signals) != 0 {
			t.Fatalf("Kill(%d): opens %d signals %v, want none", pid, sys.opens, sys.signals)
		}
	}
}
