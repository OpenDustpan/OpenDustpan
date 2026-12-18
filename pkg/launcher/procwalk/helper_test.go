package procwalk_test

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/procwalk"
)

// world is a fake of the calls of the helper.
type world struct {
	mu    sync.Mutex
	pid   int
	ppid  int
	ppids []int // the values of Getppid after the first call, in order
	sid   int
	procs map[int][2]uint64 // pid -> ppid, start
	calls []string

	nnpErr, dumpErr error
	opened          []string
}

func newWorld() *world {
	return &world{
		mu: sync.Mutex{}, pid: 60, ppid: 50, ppids: nil, sid: 60,
		procs: map[int][2]uint64{50: {1, 1}, 60: {50, 2}, 77: {50, 3}, 78: {999, 4}},
		calls: nil, nnpErr: nil, dumpErr: nil, opened: nil,
	}
}

func (w *world) rec(s string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.calls = append(w.calls, s)
}

func (w *world) signals() []string {
	w.mu.Lock()
	defer w.mu.Unlock()

	var out []string

	for _, c := range w.calls {
		if strings.HasPrefix(c, "signal") || strings.HasPrefix(c, "killall") {
			out = append(out, c)
		}
	}

	return out
}

func (w *world) sys() procwalk.HelperSystem {
	return procwalk.HelperSystem{
		SetNoNewPrivs:  func() error { w.rec("nnp"); return w.nnpErr },
		SetNotDumpable: func() error { w.rec("dump"); return w.dumpErr },
		Getpid:         func() int { return w.pid },
		Getppid: func() int {
			w.mu.Lock()
			defer w.mu.Unlock()

			if len(w.ppids) > 0 {
				v := w.ppids[0]
				w.ppids = w.ppids[1:]

				return v
			}

			return w.ppid
		},
		Getsid:  func() (int, error) { return w.sid, nil },
		KillAll: func() error { w.rec("killall"); return nil },
		ReadFile: func(name string) ([]byte, error) {
			w.mu.Lock()
			defer w.mu.Unlock()

			w.opened = append(w.opened, name)

			pidText, _, _ := strings.Cut(name, "/")

			pid, err := strconv.Atoi(pidText)
			if err != nil {
				return nil, fs.ErrNotExist
			}

			p, ok := w.procs[pid]
			if !ok {
				return nil, fs.ErrNotExist
			}

			return fmt.Appendf(nil, "%d (x) S %d%s %d 0\n", pid, p[0], strings.Repeat(" 0", 17), p[1]), nil
		},
		ReadDir: func(string) ([]string, error) {
			w.mu.Lock()
			defer w.mu.Unlock()

			names := make([]string, 0, 4+len(w.procs))
			names = append(names, "self", "0", "-1", "abc")
			for pid := range w.procs {
				names = append(names, strconv.Itoa(pid))
			}

			return names, nil
		},
		PidfdOpen: func(pid int) (procwalk.Pidfd, error) {
			w.rec("open " + strconv.Itoa(pid))

			return procwalk.Pidfd{
				Signal: func(syscall.Signal) error { w.rec("signal " + strconv.Itoa(pid)); return nil },
				Close:  func() error { return nil },
			}, nil
		},
	}
}

func (w *world) run(args, environ []string) (int, string) {
	var stderr strings.Builder

	code := procwalk.HelperMain(args, &stderr, &procwalk.HelperIO{Environ: environ, Sys: w.sys()})

	return code, stderr.String()
}

// TestSweepHelperRefusesKillAllUnderAnotherParent: in mode pid1, a parent
// that is not process 1 gets no kill(-1).
//
// Removal test: remove the check of the parent, and the fake records killall.
func TestSweepHelperRefusesKillAllUnderAnotherParent(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.ppid = 4242

	code, msg := w.run([]string{"pid1"}, nil)
	if code != 1 || len(w.signals()) != 0 ||
		!strings.Contains(msg, "refused kill(-1): its parent is process 4242, not process 1") {
		t.Fatalf("code = %d, signals = %v, stderr = %q", code, w.signals(), msg)
	}
}

func TestSweepHelperPID1KillsAllUnderProcessOne(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.ppid = 1

	if code, msg := w.run([]string{"pid1"}, nil); code != 0 || !slices.Equal(w.signals(), []string{"killall"}) {
		t.Fatalf("code = %d, signals = %v, stderr = %q", code, w.signals(), msg)
	}
}

// TestSweepHelperSubreaperModeNeverCallsKillAll walks the children of the
// launcher and never calls kill(-1).
func TestSweepHelperSubreaperModeNeverCallsKillAll(t *testing.T) {
	t.Parallel()

	w := newWorld()

	code, msg := w.run([]string{"subreaper"}, nil)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, msg)
	}

	// 77 is a child of the launcher 50. 60 is the helper. 78 has another parent.
	if got := w.signals(); !slices.Equal(got, []string{"signal 77"}) {
		t.Fatalf("signals = %v, want only process 77", got)
	}
}

// TestSweepHelperRefusesAnUnknownArgumentList: each list but pid1 and
// subreaper gives exit code 1 and no signal.
func TestSweepHelperRefusesAnUnknownArgumentList(t *testing.T) {
	t.Parallel()

	tests := [][]string{
		{"all"},
		nil,
		{"pid1", "pid1"},
		{"group", "1", "KILL"},
		{"group", "-1", "KILL"},
		{"group", "60", "KILL"},
		{"group", "77", "TERM"},
		{"group", "077x", "KILL"},
		{strings.Repeat("a", 4096)},
	}

	// Parent 1 is the parent of mode pid1, and parent 50 is the parent of mode
	// subreaper. Neither parent lets an unknown list signal.
	for _, parent := range []int{1, 50} {
		for _, args := range tests {
			w := newWorld()
			w.ppid = parent

			code, _ := w.run(args, nil)
			if code != 1 || len(w.signals()) != 0 {
				t.Errorf("parent %d, args %q: code = %d, signals = %v", parent, args, code, w.signals())
			}

			if _, err := procwalk.CheckHelperArgs(args); !errors.Is(err, procwalk.ErrHelperArgs) {
				t.Errorf("CheckHelperArgs(%q) = %v, want ErrHelperArgs", args, err)
			}
		}
	}
}

// TestSweepHelperSkipsItself: the helper is a child of the launcher in the
// scan, and gets no signal.
//
// Removal test: remove the skip of the own process ID, and process 60 gets a
// signal.
func TestSweepHelperSkipsItself(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.run([]string{"subreaper"}, nil)

	if slices.Contains(w.signals(), "signal 60") {
		t.Fatalf("signals = %v, the helper signaled itself", w.signals())
	}
}

func TestSweepHelperRefusesTheWalkUnderProcessOne(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.ppid = 1

	if code, _ := w.run([]string{"subreaper"}, nil); code != 1 || len(w.signals()) != 0 {
		t.Fatalf("code = %d, signals = %v", code, w.signals())
	}
}

// TestSweepHelperStopsWhenItsParentChanges: the parent changes after the first
// signal, so there is no second signal.
//
// Removal test: remove the second check, and process 79 gets a signal.
func TestSweepHelperStopsWhenItsParentChanges(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.procs[79] = [2]uint64{50, 5}
	// Getppid: the first call reads the parent, the second is before the first
	// signal, the third is before the second signal.
	w.ppids = []int{50, 50, 1}

	code, msg := w.run([]string{"subreaper"}, nil)
	if code != 1 || len(w.signals()) != 1 || !strings.Contains(msg, "its parent changed from process 50 to process 1") {
		t.Fatalf("code = %d, signals = %v, stderr = %q", code, w.signals(), msg)
	}
}

// TestSweepHelperGuards: each guard refuses before any signal.
func TestSweepHelperGuards(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(w *world)
		env    []string
	}{
		{"a failed no_new_privs", func(w *world) { w.nnpErr = syscall.EPERM }, nil},
		{"a failed dumpable", func(w *world) { w.dumpErr = syscall.EPERM }, nil},
		{"an environment", func(*world) {}, []string{"LD_PRELOAD=/tmp/x.so"}},
		{"another session", func(w *world) { w.sid = 50 }, nil},
	}

	for _, tt := range tests {
		w := newWorld()
		w.ppid = 1
		tt.change(w)

		if code, _ := w.run([]string{"pid1"}, tt.env); code != 1 || len(w.signals()) != 0 {
			t.Errorf("%s: code = %d, signals = %v", tt.name, code, w.signals())
		}
	}
}

// TestSweepHelperHardensBeforeAnySignal checks the order of the calls.
func TestSweepHelperHardensBeforeAnySignal(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.ppid = 1
	w.run([]string{"pid1"}, nil)

	if len(w.calls) < 3 || w.calls[0] != "nnp" || w.calls[1] != "dump" || w.calls[2] != "killall" {
		t.Fatalf("calls = %v, want nnp, dump, then the signal", w.calls)
	}
}

// TestSweepHelperReadsOnlyProc: the helper reads names below /proc only: a
// process directory and its stat file.
func TestSweepHelperReadsOnlyProc(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.run([]string{"subreaper"}, nil)

	for _, name := range w.opened {
		pid, file, _ := strings.Cut(name, "/")
		if _, err := strconv.Atoi(pid); err != nil || file != "stat" {
			t.Errorf("the helper read %q, want a stat file of a process", name)
		}
	}
}

func TestSweepHelperRefusesABadStat(t *testing.T) {
	t.Parallel()

	for _, bad := range []string{"", "1 x S", "1 (x) S abc"} {
		w := newWorld()
		sys := w.sys()
		sys.ReadFile = func(string) ([]byte, error) { return []byte(bad), nil }

		var stderr strings.Builder
		code := procwalk.HelperMain([]string{"subreaper"}, &stderr, &procwalk.HelperIO{Environ: nil, Sys: sys})
		if code != 1 {
			t.Errorf("stat %q: code = %d", bad, code)
		}
	}
}

// TestSweepHelperFailsOnAnUnreadableStat gives a stat file that the helper
// cannot read for a reason other than the end of the process. The helper
// cannot see every process, so it fails closed before any signal.
//
// Removal test: skip the process on the read error, and the helper exits 0.
func TestSweepHelperFailsOnAnUnreadableStat(t *testing.T) {
	t.Parallel()

	w := newWorld()
	sys := w.sys()
	read := sys.ReadFile
	sys.ReadFile = func(name string) ([]byte, error) {
		if name == "77/stat" {
			return nil, fs.ErrPermission
		}

		return read(name)
	}

	var stderr strings.Builder

	code := procwalk.HelperMain([]string{"subreaper"}, &stderr, &procwalk.HelperIO{Environ: nil, Sys: sys})
	if code != 1 || len(w.signals()) != 0 || !strings.Contains(stderr.String(), "cannot read /proc") {
		t.Fatalf("code = %d, signals = %v, stderr = %q", code, w.signals(), stderr.String())
	}
}
