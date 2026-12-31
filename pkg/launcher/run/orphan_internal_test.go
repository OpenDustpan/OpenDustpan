package run

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// errIdentityRead is the error of a process identity that the test cannot read.
var errIdentityRead = errors.New("the identity of the process cannot be read")

// survivor is a step process group whose leader has ended and whose child
// still runs.
type survivor struct {
	leader int
	child  int
	state  StepState
}

// startSurvivor starts a process group with a leader and a child, records
// the state that the launcher stored for the leader, and ends the leader. The
// child keeps the group alive.
func startSurvivor(t *testing.T) survivor {
	t.Helper()

	script := "sleep 30 </dev/null >/dev/null 2>&1 & echo $!; read -r _; exit 0"
	cmd := exec.CommandContext(t.Context(), "sh", "-c", script)
	cmd.SysProcAttr = sysProcAttr()

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("open the stdin pipe: %v", err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("open the stdout pipe: %v", err)
	}

	if err = cmd.Start(); err != nil {
		t.Fatalf("start the leader: %v", err)
	}

	leader := cmd.Process.Pid

	t.Cleanup(func() {
		// The test ends the group in all cases, so that no child stays.
		if killErr := syscall.Kill(-leader, syscall.SIGKILL); killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
			t.Errorf("end the group %d: %v", leader, killErr)
		}
	})

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("read the pid of the child: %v", err)
	}

	child, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("parse the pid of the child %q: %v", line, err)
	}

	ident, err := readProcessIdentity(leader)
	if err != nil {
		t.Fatalf("read the identity of the leader: %v", err)
	}

	// The leader ends. The child keeps the process group.
	if err = stdin.Close(); err != nil {
		t.Fatalf("close the stdin pipe: %v", err)
	}

	if waitErr := cmd.Wait(); waitErr != nil {
		t.Fatalf("wait for the leader: %v", waitErr)
	}

	return survivor{
		leader: leader, child: child,
		state: StepState{
			Name:          "step",
			State:         stepRunning,
			ExitCode:      -1,
			Reason:        "",
			StartedAt:     "2026-12-05T12:00:00Z",
			FinishedAt:    "",
			NextLogSeq:    0,
			LogChunks:     0,
			LogSHA256:     "",
			LogNotStore:   false,
			Pid:           leader,
			PidStart:      ident.bootID + ":" + ident.start,
			BootID:        ident.bootID,
			Sid:           ident.session,
			Reported:      false,
			CleanupMode:   "",
			SweepFailure:  "",
			UnstoredState: nil,
		},
	}
}

// processEnded reports whether pid is gone or a zombie.
func processEnded(pid int) bool {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}

	_, rest, found := strings.Cut(string(raw), ") ")

	return !found || strings.HasPrefix(rest, "Z")
}

// waitEnded waits a short time until pid has ended.
func waitEnded(t *testing.T, pid int) bool {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()

	for !processEnded(pid) {
		select {
		case <-ctx.Done():
			return processEnded(pid)
		case <-tick.C:
		}
	}

	return true
}

// TestEndOrphanSendsNoSignalWhenTheLeaderEnded proves that the launcher
// kills nothing when the stored leader has ended: the number of the group may
// belong to a new process. The child of the step keeps running, and the
// launcher writes one record that names the step.
func TestEndOrphanSendsNoSignalWhenTheLeaderEnded(t *testing.T) {
	t.Parallel()

	surv := startSurvivor(t)
	if processEnded(surv.child) {
		t.Fatalf("the child %d ended before the test", surv.child)
	}

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill

	if err := r.endOrphan(t.Context(), &surv.state); err != nil {
		t.Fatalf("endOrphan = %v", err)
	}

	if len(rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal", rec.pids)
	}

	if processEnded(surv.child) {
		t.Fatalf("the child %d ended: the launcher sent a signal", surv.child)
	}

	wantLeaderGoneRecord(t, r, 1)
}

// wantLeaderGoneRecord checks the audit record of a leader that ended: one
// record, with the step name, the number of processes that may still run,
// and the instruction to end them on the host.
func wantLeaderGoneRecord(t *testing.T, r *phaseRun, members int) {
	t.Helper()

	audit, ok := r.audit.(*guardAudit)
	if !ok {
		t.Fatalf("audit type = %T, want *guardAudit", r.audit)
	}

	audit.mu.Lock()
	defer audit.mu.Unlock()

	// The text is fixed here, not built by leaderGoneReason: a record states
	// what the platform did, and this release runs no sweep.
	want := fmt.Sprintf("the launcher restarted while step %q ran, and the leader of the step has ended; "+
		"the launcher sent no signal, %d process(es) of its session may still run, "+
		"and this launcher release runs no sweep, so end them on the host", "step", members)
	if len(audit.calls) != 1 || !strings.HasSuffix(audit.calls[0], " step "+want) {
		t.Fatalf("audit = %q, want one record with %q", audit.calls, want)
	}
}

// TestEndOrphanFailsClosedWhenTheLeaderEndedAndTheRecordFails proves that a
// record that cannot be written fails the end of the orphan: the caller
// must not store the step as ended.
func TestEndOrphanFailsClosedWhenTheLeaderEndedAndTheRecordFails(t *testing.T) {
	t.Parallel()

	c, st := fakeOrphan(t, identOf(nil, nil), membersOf())
	c.run.audit = &failingAudit{err: errScan}

	err := c.run.endOrphan(t.Context(), &st)
	if !errors.Is(err, errStepState) || !errors.Is(err, errScan) {
		t.Fatalf("endOrphan = %v, want errStepState with the audit error", err)
	}

	if len(c.rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal", c.rec.pids)
	}
}

// TestEndOrphanSendsNoSignalForAnotherBoot proves that a member of another
// boot is not the group of the step: the pid numbers of another boot mean
// nothing.
func TestEndOrphanSendsNoSignalForAnotherBoot(t *testing.T) {
	t.Parallel()

	surv := startSurvivor(t)
	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill
	surv.state.BootID = "ffffffff-ffff"
	surv.state.PidStart = "ffffffff-ffff:1"

	if err := r.endOrphan(t.Context(), &surv.state); err != nil {
		t.Fatalf("endOrphan = %v", err)
	}

	if len(rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal for another boot", rec.pids)
	}
}

// TestEndOrphanSendsNoSignalToAReusedLeaderPid proves that a live process
// with the stored pid and another start time is not the leader of the step.
func TestEndOrphanSendsNoSignalToAReusedLeaderPid(t *testing.T) {
	t.Parallel()

	cmd := exec.CommandContext(t.Context(), "sleep", "30")
	cmd.SysProcAttr = sysProcAttr()

	if err := cmd.Start(); err != nil {
		t.Fatalf("start the process: %v", err)
	}

	t.Cleanup(func() {
		if killErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); killErr != nil {
			t.Errorf("end the group: %v", killErr)
		}

		// The error is the kill signal of the test.
		if waitErr := cmd.Wait(); waitErr == nil {
			t.Error("wait = nil, want the kill signal")
		}
	})

	ident, err := readProcessIdentity(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("read the identity: %v", err)
	}

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill

	st := StepState{
		Name:          "step",
		State:         stepRunning,
		ExitCode:      -1,
		Reason:        "",
		StartedAt:     "",
		FinishedAt:    "",
		NextLogSeq:    0,
		LogChunks:     0,
		LogSHA256:     "",
		LogNotStore:   false,
		Pid:           cmd.Process.Pid,
		PidStart:      ident.bootID + ":1",
		BootID:        ident.bootID,
		Sid:           ident.session,
		Reported:      false,
		CleanupMode:   "",
		SweepFailure:  "",
		UnstoredState: nil,
	}

	if err = r.endOrphan(t.Context(), &st); err != nil {
		t.Fatalf("endOrphan = %v", err)
	}

	if len(rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal for a reused pid", rec.pids)
	}
}

// TestResumeStepRefusesAGroupThatItCannotDecide proves that a member whose
// identity the launcher cannot read gives a refusal, an audit record, no
// stored done state and no end report.
func TestResumeStepRefusesAGroupThatItCannotDecide(t *testing.T) {
	t.Parallel()

	surv := startSurvivor(t)
	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill
	r.processIdent = func(int) (processIdentity, error) { return processIdentity{}, errIdentityRead }

	if err := r.store.Store("step", surv.state); err != nil {
		t.Fatalf("store the state: %v", err)
	}

	step := stepOf()

	res := r.resumeStep(t.Context(), &step, surv.state)
	if want := orphanUnknownReason("step", r.store.Path("step")); res.reason != want || res.exitCode != -1 {
		t.Fatalf("resumeStep = %+v, want the refusal %q", res, want)
	}

	if len(rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal", rec.pids)
	}

	if refusals := guardRefusals(t, r); refusals != 1 {
		t.Fatalf("refusals = %d, want one audit entry", refusals)
	}

	tr.mu.Lock()
	ends := tr.ends
	tr.mu.Unlock()

	if ends != 0 {
		t.Fatalf("end reports = %d, want none", ends)
	}

	got, err := r.store.Load("step")
	if err != nil {
		t.Fatalf("load the state: %v", err)
	}

	if got.State != stepRunning {
		t.Fatalf("stored state = %q, want %q: the step must not be stored as done", got.State, stepRunning)
	}
}

// TestEndOrphanRefusesAStateWithoutProcessIdentity proves that endOrphan
// fails closed when the state names no boot or start.
func TestEndOrphanRefusesAStateWithoutProcessIdentity(t *testing.T) {
	t.Parallel()

	for name, mutate := range map[string]func(*StepState){
		"no boot":        func(st *StepState) { st.BootID = "" },
		"no start":       func(st *StepState) { st.PidStart = "" },
		"no sid":         func(st *StepState) { st.Sid = 0 },
		"sid is not pid": func(st *StepState) { st.Sid = 777 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
			rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
			r.kill = rec.kill

			st := StepState{
				Name:          "step",
				State:         stepRunning,
				ExitCode:      -1,
				Reason:        "",
				StartedAt:     "",
				FinishedAt:    "",
				NextLogSeq:    0,
				LogChunks:     0,
				LogSHA256:     "",
				LogNotStore:   false,
				Pid:           12345,
				PidStart:      "0123abcd-0000:42",
				BootID:        "0123abcd-0000",
				Sid:           12345,
				Reported:      false,
				CleanupMode:   "",
				SweepFailure:  "",
				UnstoredState: nil,
			}
			mutate(&st)

			if err := r.endOrphan(t.Context(), &st); !errors.Is(err, ErrStepState) {
				t.Fatalf("endOrphan = %v, want ErrStepState", err)
			}

			if len(rec.pids) != 0 {
				t.Fatalf("kill pids = %v, want no signal", rec.pids)
			}
		})
	}
}

// TestScanGroupMembersSkipsAnotherProcessInGroupZero proves that a stat file
// of another process with group 0 is skipped: a kernel thread or a process
// that ended gives such a line, and it must not stop the scan.
func TestScanGroupMembersSkipsAnotherProcessInGroupZero(t *testing.T) {
	t.Parallel()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the root: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the root: %v", closeErr)
		}
	})

	// Fields after the name: state, ppid, group, session, then the others.
	// The start time is the last of the 20 fields.
	zero := "S 0 0 0 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 7"
	member := "S 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 42"

	for pid, stat := range map[string]string{"7": zero, "42": member} {
		if err = root.Mkdir(pid, 0o700); err != nil {
			t.Fatalf("make the directory %q: %v", pid, err)
		}

		if err = root.WriteFile(pid+"/stat", []byte(pid+" (process) "+stat), 0o600); err != nil {
			t.Fatalf("write the stat file %q: %v", pid, err)
		}
	}

	info, err := readStat(root, 7)
	if err != nil || info.group != 0 {
		t.Fatalf("readStat = %+v, %v, want group 0 and no error", info, err)
	}

	members, err := scanGroupMembers(root, 42)
	if err != nil {
		t.Fatalf("scanGroupMembers = %v, want no error for a group 0 entry", err)
	}

	if len(members) != 1 || members[0] != 42 {
		t.Fatalf("scanGroupMembers = %v, want [42]", members)
	}
}

// TestReadProcessIdentityRefusesAPidBelowOne proves that the read of an
// identity refuses a pid that is not positive.
func TestReadProcessIdentityRefusesAPidBelowOne(t *testing.T) {
	t.Parallel()

	for _, pid := range []int{0, -1} {
		if _, err := readProcessIdentity(pid); !errors.Is(err, ErrStepState) {
			t.Fatalf("readProcessIdentity(%d) = %v, want ErrStepState", pid, err)
		}
	}
}

// TestStepStoreRefusesARunningStateWithoutIdentity proves that a running
// state with a pid and no boot or no start is refused on write and on read.
func TestStepStoreRefusesARunningStateWithoutIdentity(t *testing.T) {
	t.Parallel()

	for name, mutate := range map[string]func(*StepState){
		"no boot":            func(st *StepState) { st.BootID = "" },
		"no start":           func(st *StepState) { st.PidStart = "" },
		"no sid":             func(st *StepState) { st.Sid = 0 },
		"sid other than pid": func(st *StepState) { st.Sid = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			st := StepState{
				Name:          "step",
				State:         stepRunning,
				ExitCode:      -1,
				Reason:        "",
				StartedAt:     "",
				FinishedAt:    "",
				NextLogSeq:    0,
				LogChunks:     0,
				LogSHA256:     "",
				LogNotStore:   false,
				Pid:           4242,
				PidStart:      "0123abcd-0000:42",
				BootID:        "0123abcd-0000",
				Sid:           4242,
				Reported:      false,
				CleanupMode:   "",
				SweepFailure:  "",
				UnstoredState: nil,
			}
			mutate(&st)

			if err := guardStore(t).Store("step", st); !errors.Is(err, ErrStepState) {
				t.Fatalf("Store = %v, want ErrStepState", err)
			}

			if err := st.validateProcess(); !errors.Is(err, ErrStepState) {
				t.Fatalf("validateProcess = %v, want ErrStepState", err)
			}
		})
	}
}

// TestStepStoreLoadRefusesAFileOverTheBound proves that a state file larger
// than the bound is refused without a full read.
func TestStepStoreLoadRefusesAFileOverTheBound(t *testing.T) {
	t.Parallel()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the root: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the root: %v", closeErr)
		}
	})

	big := strings.Repeat("a", maxStepStateBytes+1)
	if err = root.WriteFile("step", []byte(big), 0o600); err != nil {
		t.Fatalf("write the file: %v", err)
	}

	_, err = NewStepState(root).Load("step")
	if !errors.Is(err, ErrStepState) || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("Load = %v, want ErrStepState for a file over the bound", err)
	}

	// A file at the bound is read and then refused as invalid JSON, not as too large.
	exact := strings.Repeat(" ", maxStepStateBytes)
	if err = root.WriteFile("step", []byte(exact), 0o600); err != nil {
		t.Fatalf("write the file: %v", err)
	}

	_, err = NewStepState(root).Load("step")
	if err == nil || strings.Contains(err.Error(), "more than") {
		t.Fatalf("Load = %v, want a decode failure and not a size failure", err)
	}
}

// orphanCase is a run whose identity reads and group scan a test sets.
type orphanCase struct {
	run *phaseRun
	rec *killRecorder
	tr  *guardTransport
}

// fakeOrphan returns a run with the injected reads. The stored step has the
// pid 9998 and the start time 100 in the boot "0123abcd-0000".
func fakeOrphan(
	t *testing.T,
	ident func(pid int) (processIdentity, error),
	members func(pgid int) ([]int, error),
) (orphanCase, StepState) {
	t.Helper()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill
	r.processIdent = ident
	r.members = members

	st := StepState{
		Name:          "step",
		State:         stepRunning,
		ExitCode:      -1,
		Reason:        "",
		StartedAt:     "2026-12-05T12:00:00Z",
		FinishedAt:    "",
		NextLogSeq:    0,
		LogChunks:     0,
		LogSHA256:     "",
		LogNotStore:   false,
		Pid:           9998,
		PidStart:      "0123abcd-0000:100",
		BootID:        "0123abcd-0000",
		Sid:           9998,
		Reported:      false,
		CleanupMode:   "",
		SweepFailure:  "",
		UnstoredState: nil,
	}

	return orphanCase{run: r, rec: rec, tr: tr}, st
}

// errScan is the error of a failed scan of the process groups.
var errScan = errors.New("the process groups cannot be scanned")

// identOf returns an identity read that answers from table. A pid that the
// table does not hold has ended.
func identOf(table map[int]processIdentity, failing map[int]error) func(int) (processIdentity, error) {
	return func(pid int) (processIdentity, error) {
		if err, ok := failing[pid]; ok {
			return processIdentity{}, err
		}

		if ident, ok := table[pid]; ok {
			return ident, nil
		}

		return processIdentity{}, os.ErrNotExist
	}
}

// membersOf returns a group scan that answers the list pids.
func membersOf(pids ...int) func(int) ([]int, error) {
	return func(int) ([]int, error) { return pids, nil }
}

// TestEndOrphanSendsNoSignalForALiveReusedLeaderWithAChildFirst proves that
// a live process with the stored pid and another start time ends the
// decision, also when a child of its group comes first in the member list
// (the directory "10001" sorts before "9998"). The group is not the group of
// the step, so no signal goes out.
func TestEndOrphanSendsNoSignalForALiveReusedLeaderWithAChildFirst(t *testing.T) {
	t.Parallel()

	ident := identOf(map[int]processIdentity{
		9998:  {bootID: "0123abcd-0000", start: "555", group: 9998, session: 9998},
		10001: {bootID: "0123abcd-0000", start: "560", group: 9998, session: 9998},
	}, nil)

	c, st := fakeOrphan(t, ident, membersOf(10001, 9998))

	if err := c.run.endOrphan(t.Context(), &st); err != nil {
		t.Fatalf("endOrphan = %v", err)
	}

	if len(c.rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal for a reused group", c.rec.pids)
	}
}

// TestEndOrphanKillsALiveLeaderOnce proves that the live leader with the
// stored start time gives one kill of its group.
func TestEndOrphanKillsALiveLeaderOnce(t *testing.T) {
	t.Parallel()

	ident := identOf(map[int]processIdentity{
		9998: {bootID: "0123abcd-0000", start: "100", group: 9998, session: 9998},
	}, nil)

	c, st := fakeOrphan(t, ident, membersOf())

	if err := c.run.endOrphan(t.Context(), &st); err != nil {
		t.Fatalf("endOrphan = %v", err)
	}

	if pids := c.rec.pids; len(pids) != 1 || pids[0] != -9998 {
		t.Fatalf("kill pids = %v, want [-9998]", pids)
	}
}

// TestEndOrphanRefusesALeaderThatLeadsAnotherGroup proves that a live process
// with the stored identity that does not lead its own group gets no signal
// and gives an error.
func TestEndOrphanRefusesALeaderThatLeadsAnotherGroup(t *testing.T) {
	t.Parallel()

	ident := identOf(map[int]processIdentity{
		9998: {bootID: "0123abcd-0000", start: "100", group: 1, session: 9998},
	}, nil)

	c, st := fakeOrphan(t, ident, membersOf())

	if err := c.run.endOrphan(t.Context(), &st); !errors.Is(err, ErrStepState) {
		t.Fatalf("endOrphan = %v, want ErrStepState", err)
	}

	if len(c.rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal", c.rec.pids)
	}
}

// TestEndOrphanFailsClosed proves that each read that fails gives an error
// and no signal: a leader that cannot be read, a member that cannot be read
// while the leader has ended, a scan that fails, and a member that started
// before the leader.
func TestEndOrphanFailsClosed(t *testing.T) {
	t.Parallel()

	goodMember := processIdentity{bootID: "0123abcd-0000", start: "150", group: 9998, session: 9998}

	tests := []struct {
		name    string
		ident   func(int) (processIdentity, error)
		members func(int) ([]int, error)
	}{
		{
			name:    "leader read fails",
			ident:   identOf(nil, map[int]error{9998: errIdentityRead}),
			members: membersOf(10001),
		},
		{
			name:    "member read fails and the leader ended",
			ident:   identOf(nil, map[int]error{10001: errIdentityRead}),
			members: membersOf(10001),
		},
		{
			name:    "scan fails",
			ident:   identOf(map[int]processIdentity{10001: goodMember}, nil),
			members: func(int) ([]int, error) { return nil, errScan },
		},
		{
			name: "member started before the leader",
			ident: identOf(map[int]processIdentity{
				10001: {bootID: "0123abcd-0000", start: "99", group: 9998, session: 9998},
			}, nil),
			members: membersOf(10001),
		},
		{
			name: "one member in another session",
			ident: identOf(map[int]processIdentity{
				10001: goodMember,
				10002: {bootID: "0123abcd-0000", start: "150", group: 9998, session: 777},
			}, nil),
			members: membersOf(10001, 10002),
		},
		{
			name: "one member started before the leader",
			ident: identOf(map[int]processIdentity{
				10001: goodMember,
				10002: {bootID: "0123abcd-0000", start: "99", group: 9998, session: 9998},
			}, nil),
			members: membersOf(10001, 10002),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, st := fakeOrphan(t, tt.ident, tt.members)

			if err := c.run.endOrphan(t.Context(), &st); err == nil {
				t.Fatal("endOrphan = nil, want an error")
			}

			if len(c.rec.pids) != 0 {
				t.Fatalf("kill pids = %v, want no signal", c.rec.pids)
			}
		})
	}
}

// TestEndOrphanSkipsAMemberThatEnded proves that a member that ended during
// the scan is skipped, and that the other member decides.
func TestEndOrphanSkipsAMemberThatEnded(t *testing.T) {
	t.Parallel()

	ident := identOf(map[int]processIdentity{
		10002: {bootID: "0123abcd-0000", start: "150", group: 9998, session: 9998},
	}, nil)

	c, st := fakeOrphan(t, ident, membersOf(10001, 10002))

	if err := c.run.endOrphan(t.Context(), &st); err != nil {
		t.Fatalf("endOrphan = %v", err)
	}

	if len(c.rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal", c.rec.pids)
	}

	wantLeaderGoneRecord(t, c.run, 1)
}

// TestEndOrphanSendsNoSignalToAnEmptyGroup proves that a group with no
// member needs no signal.
func TestEndOrphanSendsNoSignalToAnEmptyGroup(t *testing.T) {
	t.Parallel()

	c, st := fakeOrphan(t, identOf(nil, nil), membersOf())

	if err := c.run.endOrphan(t.Context(), &st); err != nil {
		t.Fatalf("endOrphan = %v", err)
	}

	if len(c.rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal", c.rec.pids)
	}
}

// TestResumeStepRefusesWhenTheScanFails proves that a failed scan, a failed
// member read and a member that started before the leader each give the
// refusal with the name of the step, one audit entry, no end report and a
// state that is not done.
func TestResumeStepRefusesWhenTheScanFails(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		ident   func(int) (processIdentity, error)
		members func(int) ([]int, error)
	}{
		{"scan fails", identOf(nil, nil), func(int) ([]int, error) { return nil, errScan }},
		{"member read fails", identOf(nil, map[int]error{10001: errIdentityRead}), membersOf(10001)},
		{
			"member older than the leader",
			identOf(map[int]processIdentity{
				10001: {bootID: "0123abcd-0000", start: "1", group: 9998, session: 9998},
			}, nil),
			membersOf(10001),
		},
		{
			// The leader ended and each member started after it, but one
			// member is in another session: the group is not the group of
			// the step.
			"member in another session",
			identOf(map[int]processIdentity{
				10001: {bootID: "0123abcd-0000", start: "150", group: 9998, session: 9998},
				10002: {bootID: "0123abcd-0000", start: "160", group: 9998, session: 777},
			}, nil),
			membersOf(10001, 10002),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, st := fakeOrphan(t, tt.ident, tt.members)

			if err := c.run.store.Store("step", st); err != nil {
				t.Fatalf("store the state: %v", err)
			}

			assertOrphanRefused(t, &c, &st)
		})
	}
}

// assertOrphanRefused resumes the step and checks the refusal: the reason
// names the step, one audit entry, no end report, no signal and a state that
// is still running.
func assertOrphanRefused(t *testing.T, c *orphanCase, st *StepState) {
	t.Helper()

	step := stepOf()

	res := c.run.resumeStep(t.Context(), &step, *st)
	if want := orphanUnknownReason("step", c.run.store.Path("step")); res.reason != want {
		t.Fatalf("resumeStep reason = %q, want %q", res.reason, want)
	}

	if !strings.Contains(res.reason, `"step"`) {
		t.Fatalf("reason %q does not name the step", res.reason)
	}

	if refusals := guardRefusals(t, c.run); refusals != 1 {
		t.Fatalf("refusals = %d, want one audit entry", refusals)
	}

	c.tr.mu.Lock()
	ends := c.tr.ends
	c.tr.mu.Unlock()

	if ends != 0 || len(c.rec.pids) != 0 {
		t.Fatalf("end reports = %d, kill pids = %v, want none", ends, c.rec.pids)
	}

	got, err := c.run.store.Load("step")
	if err != nil || got.State != stepRunning {
		t.Fatalf("stored state = %+v, %v, want the running state", got, err)
	}
}

// TestIdentityInRefusesAGroupThatIsNotPositive proves that the read of an
// identity refuses a stat file whose process group is 0 or negative, and
// returns the group of a valid one.
func TestIdentityInRefusesAGroupThatIsNotPositive(t *testing.T) {
	t.Parallel()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the root: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the root: %v", closeErr)
		}
	})

	for pid, group := range map[string]string{"7": "0", "8": "-5", "9": "9"} {
		stat := pid + " (process) S 1 " + group + " " + group + " 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 42"

		if err = root.Mkdir(pid, 0o700); err != nil {
			t.Fatalf("make the directory %q: %v", pid, err)
		}

		if err = root.WriteFile(pid+"/stat", []byte(stat), 0o600); err != nil {
			t.Fatalf("write the stat file %q: %v", pid, err)
		}
	}

	for _, pid := range []int{7, 8} {
		if _, err = identityIn(root, "0123abcd-0000", pid); !errors.Is(err, ErrStepState) {
			t.Fatalf("identityIn(%d) = %v, want ErrStepState", pid, err)
		}
	}

	ident, err := identityIn(root, "0123abcd-0000", 9)
	if err != nil || ident.group != 9 || ident.start != "42" {
		t.Fatalf("identityIn(9) = %+v, %v, want group 9 and start 42", ident, err)
	}
}

// TestParseStatReturnsTheSession proves that the stat parse returns the
// session field, and refuses a negative one.
func TestParseStatReturnsTheSession(t *testing.T) {
	t.Parallel()

	info, ok := parseStat([]byte("42 (process) S 1 17 23 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 99"))
	if !ok || info.group != 17 || info.session != 23 || info.start != "99" {
		t.Fatalf("parseStat = %+v, %v, want group 17, session 23, start 99", info, ok)
	}

	if _, ok = parseStat([]byte("42 (process) S 1 17 -3 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 99")); ok {
		t.Fatal("parseStat accepted a negative session")
	}
}

// onStartCase runs onStart for a process in the given group and session and returns the
// stored state and the error of onStart.
func onStartCase(t *testing.T, group, session int) (StepState, error) {
	t.Helper()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	r.processIdent = func(int) (processIdentity, error) {
		return processIdentity{bootID: "0123abcd-0000", start: "42", group: group, session: session}, nil
	}

	starting := StepState{
		Name: "step", State: stepStarting, ExitCode: -1, Reason: "", StartedAt: "2026-12-05T12:00:00Z",
		FinishedAt: "", NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0,
		PidStart: "", BootID: "", Sid: 0, Reported: false, CleanupMode: "", SweepFailure: "",
		UnstoredState: nil,
	}
	if err := r.store.Store("step", starting); err != nil {
		t.Fatalf("store the starting state: %v", err)
	}

	startErr := r.onStart("step", 12345)

	got, err := r.store.Load("step")
	if err != nil {
		t.Fatalf("load the state: %v", err)
	}

	return got, startErr
}

// TestOnStartStoresTheSession proves that the start of a step stores the
// session of the leader next to the boot and the start.
func TestOnStartStoresTheSession(t *testing.T) {
	t.Parallel()

	got, err := onStartCase(t, 12345, 12345)
	if err != nil || got.Sid != 12345 {
		t.Fatalf("stored state = %+v, %v, want the session 12345", got, err)
	}
}

// TestOnStartRefusesALeaderWithoutASession proves that a leader that reports
// no session is not stored as running.
func TestOnStartRefusesALeaderWithoutASession(t *testing.T) {
	t.Parallel()

	got, err := onStartCase(t, 12345, 0)
	if err == nil || got.State == stepRunning {
		t.Fatalf("onStart = %v with the state %+v, want an error and no running state", err, got)
	}
}

// TestOnStartRefusesAProcessThatLeadsNoSessionAndGroup proves that onStart
// stores no running state for a process that is not the leader of its own
// session and of its own group. Each case breaks one of the two facts.
func TestOnStartRefusesAProcessThatLeadsNoSessionAndGroup(t *testing.T) {
	t.Parallel()

	for name, ids := range map[string][2]int{
		"another session": {12345, 31337},
		"another group":   {31337, 12345},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := onStartCase(t, ids[0], ids[1])
			if err == nil || got.State == stepRunning {
				t.Fatalf("onStart = %v with the state %+v, want an error and no running state", err, got)
			}
		})
	}
}

// TestEndOrphanLogsThatTheLauncherSentNoSignal proves that the launcher logs
// the fixed leader-gone text with the step name when the leader has ended.
func TestEndOrphanLogsThatTheLauncherSentNoSignal(t *testing.T) {
	t.Parallel()

	surv := startSurvivor(t)

	var buf bytes.Buffer

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	r.kill = (&killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}).kill
	r.log = slog.New(slog.NewTextHandler(&buf, nil))

	if err := r.endOrphan(t.Context(), &surv.state); err != nil {
		t.Fatalf("endOrphan = %v", err)
	}

	got := buf.String()
	for _, want := range []string{
		"the leader of the step has ended; the launcher sent no signal and runs no sweep, so end the processes of its session on the host",
		"step=" + surv.state.Name,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("log = %q, want it to contain %q", got, want)
		}
	}
}

// TestProcessGoneSkipsAnEndedProcess gives processGone the errors that the
// read of /proc/<pid>/stat gives for a process that ended after the scan
// listed it, wrapped as readStat wraps them. ENOENT and ESRCH ("no such
// process") are gone. Any other error is a failed read: the scan fails, so
// that a partial list never lets an orphan run.
//
// Removal test: remove the ESRCH clause of processGone, and the row of ESRCH
// fails.
func TestProcessGoneSkipsAnEndedProcess(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"no such file", fmt.Errorf("read the stat of pid 7: %w", os.ErrNotExist), true},
		{"no such process", fmt.Errorf("read the stat of pid 7: %w", syscall.ESRCH), true},
		{"a path error with no such process", &os.PathError{Op: "openat", Path: "7/stat", Err: syscall.ESRCH}, true},
		{"permission denied", fmt.Errorf("read the stat of pid 7: %w", syscall.EACCES), false},
		{"an I/O error", fmt.Errorf("read the stat of pid 7: %w", syscall.EIO), false},
		{"a stat that does not parse", fmt.Errorf("%w: stat of pid 7", ErrStepState), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := processGone(tt.err); got != tt.want {
				t.Fatalf("processGone(%v) = %t, want %t", tt.err, got, tt.want)
			}
		})
	}
}

// inRemovalStat is a stat file that Linux gave for a task in removal: -1 for
// the process group and for the session.
const inRemovalStat = "7 (true) X 0 -1 -1 0 -1 4227084 57 0 0 0 0 0 0 0 20 0 0 0 6325"

// TestSettledStatReadsATaskInRemovalAgain gives the read of a stat file a task
// in removal. The read never ends with the first answer: it gives the process
// that continues with the pid, or the error of a pid that is gone. A file that
// stays at -1 comes back as it is, and parseStat refuses it.
//
// Removal test: remove the loop of settledStat, and the first four rows fail.
// Look at only one of the two fields in inRemoval, and a row with one field at
// -1 fails.
func TestSettledStatReadsATaskInRemovalAgain(t *testing.T) {
	t.Parallel()

	const (
		live         = "7 (step) S 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 99"
		onlyGroup    = "7 (step) S 1 -1 42 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 99"
		onlySession  = "7 (step) S 1 42 -1 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 99"
		hostileName  = "7 (a) X 0 -1 -1 0) S 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 99"
		shortRemoval = "7 (true) X 0 -1 -1 0"
	)

	tests := []struct {
		name  string
		stats []string // the last one repeats; "" is ENOENT
		reads int
		want  string
	}{
		{"the process ends", []string{inRemovalStat, ""}, 2, ""},
		{"the process ends later", []string{inRemovalStat, inRemovalStat, inRemovalStat, ""}, 4, ""},
		{"the process continues after an exec", []string{inRemovalStat, live}, 2, live},
		{"it stays in removal", []string{inRemovalStat}, statReads, inRemovalStat},
		{"a process that runs", []string{live}, 1, live},
		{"only the group", []string{onlyGroup}, 1, onlyGroup},
		{"only the session", []string{onlySession}, 1, onlySession},
		{"a name that looks like a removal", []string{hostileName}, 1, hostileName},
		{"a short file", []string{shortRemoval}, 1, shortRemoval},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			reads := 0
			raw, err := settledStat(func() ([]byte, error) {
				stat := tt.stats[min(reads, len(tt.stats)-1)]
				reads++

				if stat == "" {
					return nil, os.ErrNotExist
				}

				return []byte(stat), nil
			})

			if reads != tt.reads || string(raw) != tt.want || processGone(err) != (tt.want == "") {
				t.Fatalf("settledStat = %q, %v after %d reads, want %q after %d", raw, err, reads, tt.want, tt.reads)
			}
		})
	}
}

// TestScanFailsOnATaskThatStaysInRemoval checks that the scan never skips a
// process whose stat file stays at -1: nobody knows if it is a member, so the
// scan fails and gives no list. The scan then never hides a possible member.
//
// Removal test: let the scan skip a stat file of a task in removal, and this
// test fails.
func TestScanFailsOnATaskThatStaysInRemoval(t *testing.T) {
	t.Parallel()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the root: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the root: %v", closeErr)
		}
	})

	if err = root.Mkdir("7", 0o700); err != nil {
		t.Fatalf("make the directory: %v", err)
	}

	if err = root.WriteFile("7/stat", []byte(inRemovalStat), 0o600); err != nil {
		t.Fatalf("write the stat file: %v", err)
	}

	members, err := scanGroupMembers(root, 42)
	if !errors.Is(err, ErrStepState) || processGone(err) || members != nil {
		t.Fatalf("scanGroupMembers = %v, %v, want ErrStepState and no list", members, err)
	}

	// The same holds for the identity of one process, which endOrphan reads for
	// the leader of the step.
	if _, err = identityIn(root, "0123abcd-0000", 7); !errors.Is(err, ErrStepState) || processGone(err) {
		t.Fatalf("identityIn = %v, want ErrStepState and not a process that is gone", err)
	}
}

// TestScanFindsAMemberAfterItsRemovalRead checks that the scan reads the file of
// the process again: the first read shows a task in removal, and the next read
// shows a live member of the group. The stat file is a FIFO at first. Its writer
// opens it only when the scan has opened it, and puts the file of the live
// process in its place before the first read ends, so the order is fixed.
//
// Removal test: read the file in readStat only one time, and this test fails.
func TestScanFindsAMemberAfterItsRemovalRead(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	stat, live := filepath.Join(dir, "7", "stat"), filepath.Join(dir, "7", "live")

	if err := os.Mkdir(filepath.Join(dir, "7"), 0o700); err != nil {
		t.Fatalf("make the directory: %v", err)
	}

	if err := syscall.Mkfifo(stat, 0o600); err != nil {
		t.Fatalf("make the FIFO: %v", err)
	}

	content := strings.Replace(inRemovalStat, " -1 -1 ", " 42 42 ", 1)
	if err := os.WriteFile(live, []byte(content), 0o600); err != nil {
		t.Fatalf("write the live stat file: %v", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open the root: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the root: %v", closeErr)
		}
	})

	written := make(chan error, 1)

	go func() { written <- removalThenLive(root, "7/stat", "7/live") }()

	members, err := scanGroupMembers(root, 42)
	if writeErr := <-written; writeErr != nil {
		t.Fatalf("write the FIFO: %v", writeErr)
	}

	if err != nil || !slices.Equal(members, []int{7}) {
		t.Fatalf("scanGroupMembers = %v, %v, want the member 7", members, err)
	}
}

// removalThenLive waits for a reader of the FIFO stat, moves live to its name,
// and then gives the reader the content of a task in removal.
func removalThenLive(root *os.Root, stat, live string) error {
	fifo, err := root.OpenFile(stat, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("open the FIFO: %w", err)
	}

	renameErr := root.Rename(live, stat)
	_, writeErr := fifo.WriteString(inRemovalStat)

	return errors.Join(renameErr, writeErr, fifo.Close())
}
