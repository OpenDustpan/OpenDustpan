package run

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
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
			Name: "step", State: stepRunning, ExitCode: -1, Reason: "", StartedAt: "2026-12-05T12:00:00Z",
			FinishedAt: "", NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: leader,
			PidStart: ident.bootID + ":" + ident.start, BootID: ident.bootID, Reported: false,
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

	deadline := time.Now().Add(5 * time.Second)

	for time.Now().Before(deadline) {
		if processEnded(pid) {
			return true
		}

		select {
		case <-t.Context().Done():
			return processEnded(pid)
		case <-time.After(10 * time.Millisecond):
		}
	}

	return processEnded(pid)
}

// TestEndOrphanEndsAChildThatSurvivesItsLeader proves that a child that
// outlives its leader is killed. The leader is gone, so a check that needs
// the leader would store the step as ended and leave the child running.
func TestEndOrphanEndsAChildThatSurvivesItsLeader(t *testing.T) {
	t.Parallel()

	surv := startSurvivor(t)
	if processEnded(surv.child) {
		t.Fatalf("the child %d ended before the test", surv.child)
	}

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))

	if err := r.endOrphan(&surv.state); err != nil {
		t.Fatalf("endOrphan = %v", err)
	}

	if !waitEnded(t, surv.child) {
		t.Fatalf("the child %d still runs after endOrphan", surv.child)
	}
}

// TestEndOrphanKillsTheGroupOnceForAMemberWithTheBoot proves that a member
// of the group in the same boot gives one kill of the group, with a leader
// that ended.
func TestEndOrphanKillsTheGroupOnceForAMemberWithTheBoot(t *testing.T) {
	t.Parallel()

	surv := startSurvivor(t)
	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill

	if err := r.endOrphan(&surv.state); err != nil {
		t.Fatalf("endOrphan = %v", err)
	}

	if pids := rec.pids; len(pids) != 1 || pids[0] != -surv.leader {
		t.Fatalf("kill pids = %v, want [%d]", pids, -surv.leader)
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

	if err := r.endOrphan(&surv.state); err != nil {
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
		Name: "step", State: stepRunning, ExitCode: -1, Reason: "", StartedAt: "", FinishedAt: "",
		NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: cmd.Process.Pid,
		PidStart: ident.bootID + ":1", BootID: ident.bootID, Reported: false,
	}

	if err = r.endOrphan(&st); err != nil {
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
	if res.reason != orphanUnknownReason || res.exitCode != -1 {
		t.Fatalf("resumeStep = %+v, want the refusal %q", res, orphanUnknownReason)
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
		"no boot":  func(st *StepState) { st.BootID = "" },
		"no start": func(st *StepState) { st.PidStart = "" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
			rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
			r.kill = rec.kill

			st := StepState{
				Name: "step", State: stepRunning, ExitCode: -1, Reason: "", StartedAt: "", FinishedAt: "",
				NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 12345,
				PidStart: "0123abcd-0000:42", BootID: "0123abcd-0000", Reported: false,
			}
			mutate(&st)

			if err := r.endOrphan(&st); !errors.Is(err, ErrStepState) {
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

	group, _, err := readGroupAndStart(root, 7)
	if err != nil || group != 0 {
		t.Fatalf("readGroupAndStart = %d, %v, want group 0 and no error", group, err)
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
		"no boot":  func(st *StepState) { st.BootID = "" },
		"no start": func(st *StepState) { st.PidStart = "" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			st := StepState{
				Name: "step", State: stepRunning, ExitCode: -1, Reason: "", StartedAt: "", FinishedAt: "",
				NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 12345,
				PidStart: "0123abcd-0000:42", BootID: "0123abcd-0000", Reported: false,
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
