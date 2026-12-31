//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package run

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

// Each test in this file sends hostile input to one check of the session and
// group facts of a step. A step starts in its own session, so the stored
// session is the stored pid.

// TestEndOrphanRefusesAStateWhoseSessionIsNotItsPid proves that the orphan
// check fails closed when the stored session is not the stored pid.
func TestEndOrphanRefusesAStateWhoseSessionIsNotItsPid(t *testing.T) {
	t.Parallel()

	c, st := fakeOrphan(t, identOf(nil, nil), membersOf())
	st.Sid = 777

	if err := c.run.endOrphan(t.Context(), &st); !errors.Is(err, ErrStepState) {
		t.Fatalf("endOrphan = %v, want ErrStepState", err)
	}

	if len(c.rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal", c.rec.pids)
	}
}

// TestEndOrphanRefusesAStartTimeThatIsNotANumber proves that a stored start
// that is not a decimal number of 64 bits gives an error and no signal.
func TestEndOrphanRefusesAStartTimeThatIsNotANumber(t *testing.T) {
	t.Parallel()

	for name, start := range map[string]string{
		"letter":      "0123abcd-0000:x",
		"over uint64": "0123abcd-0000:18446744073709551616",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, st := fakeOrphan(t, identOf(nil, nil), membersOf())
			st.PidStart = start

			if err := c.run.endOrphan(t.Context(), &st); !errors.Is(err, ErrStepState) {
				t.Fatalf("endOrphan = %v, want ErrStepState", err)
			}

			if len(c.rec.pids) != 0 {
				t.Fatalf("kill pids = %v, want no signal", c.rec.pids)
			}
		})
	}
}

// TestEndOrphanRefusesALiveLeaderOfAnotherSession proves that a live process
// with the stored pid and the stored start, in another session, gets no
// signal and gives an error.
func TestEndOrphanRefusesALiveLeaderOfAnotherSession(t *testing.T) {
	t.Parallel()

	ident := identOf(map[int]processIdentity{
		9998: {bootID: "0123abcd-0000", start: "100", group: 9998, session: 1},
	}, nil)

	c, st := fakeOrphan(t, ident, membersOf())

	if err := c.run.endOrphan(t.Context(), &st); !errors.Is(err, ErrStepState) {
		t.Fatalf("endOrphan = %v, want ErrStepState", err)
	}

	if len(c.rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal", c.rec.pids)
	}
}

// TestEndOrphanSendsNoSignalWhenTheStoredPidRunsAgain proves the race of the
// probe: the read of the stored pid finds no process, then a new process has
// the pid and a child, and the scan lists both. A member with the stored pid
// means that the pid is in use again, so the group is not the group of the
// step.
func TestEndOrphanSendsNoSignalWhenTheStoredPidRunsAgain(t *testing.T) {
	t.Parallel()

	table := map[int]processIdentity{
		9998:  {bootID: "0123abcd-0000", start: "555", group: 9998, session: 9998},
		10001: {bootID: "0123abcd-0000", start: "560", group: 9998, session: 9998},
	}
	reads := 0
	ident := func(pid int) (processIdentity, error) {
		reads++
		if reads == 1 {
			return processIdentity{}, os.ErrNotExist
		}

		return identOf(table, nil)(pid)
	}

	c, st := fakeOrphan(t, ident, membersOf(9998, 10001))

	if err := c.run.endOrphan(t.Context(), &st); err != nil {
		t.Fatalf("endOrphan = %v", err)
	}

	if len(c.rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal for a pid that runs again", c.rec.pids)
	}
}

// TestEndOrphanRefusesAMemberInAnotherGroup proves that a member that the
// scan lists for the group but that now has another group gives an error and
// no signal, also when its session and its start are valid.
func TestEndOrphanRefusesAMemberInAnotherGroup(t *testing.T) {
	t.Parallel()

	ident := identOf(map[int]processIdentity{
		10001: {bootID: "0123abcd-0000", start: "150", group: 1, session: 9998},
	}, nil)

	c, st := fakeOrphan(t, ident, membersOf(10001))

	if err := c.run.endOrphan(t.Context(), &st); !errors.Is(err, ErrStepState) {
		t.Fatalf("endOrphan = %v, want ErrStepState", err)
	}

	if len(c.rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal", c.rec.pids)
	}
}

// TestEndOrphanRefusesAMemberStartThatDoesNotParse proves that a member whose
// start is not a number gives an error and no signal.
func TestEndOrphanRefusesAMemberStartThatDoesNotParse(t *testing.T) {
	t.Parallel()

	ident := identOf(map[int]processIdentity{
		10001: {bootID: "0123abcd-0000", start: "x1", group: 9998, session: 9998},
	}, nil)

	c, st := fakeOrphan(t, ident, membersOf(10001))
	// A leader start of 0 makes the order check pass for the number that a
	// failed parse returns, so only the parse check can refuse the member.
	st.PidStart = "0123abcd-0000:0"

	if err := c.run.endOrphan(t.Context(), &st); !errors.Is(err, ErrStepState) {
		t.Fatalf("endOrphan = %v, want ErrStepState", err)
	}

	if len(c.rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal", c.rec.pids)
	}
}

// TestEndOrphanAcceptsAMemberThatStartedWithTheLeader proves that a member
// whose start equals the start of the leader is a member of the step: it
// started in the same clock tick, and the group ends.
func TestEndOrphanAcceptsAMemberThatStartedWithTheLeader(t *testing.T) {
	t.Parallel()

	ident := identOf(map[int]processIdentity{
		10001: {bootID: "0123abcd-0000", start: "100", group: 9998, session: 9998},
	}, nil)

	c, st := fakeOrphan(t, ident, membersOf(10001))

	if err := c.run.endOrphan(t.Context(), &st); err != nil {
		t.Fatalf("endOrphan = %v", err)
	}

	if len(c.rec.pids) != 0 {
		t.Fatalf("kill pids = %v, want no signal", c.rec.pids)
	}

	wantLeaderGoneRecord(t, c.run, 1)
}

// TestValidateRefusesASessionThatIsNotThePid proves that a running state
// whose session is not its pid is not valid, and that a state in another
// state with a negative session is not valid.
func TestValidateRefusesASessionThatIsNotThePid(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*StepState){
		"running with another session":   func(st *StepState) { st.Sid = 777 },
		"done with a negative session":   func(st *StepState) { st.State = stepDone; st.Sid = -1 },
		"done with a sid other than pid": func(st *StepState) { st.State = stepDone; st.Sid = 777 },
		"starting with a session":        func(st *StepState) { st.State = stepStarting; st.Pid = 0; st.Sid = 777 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			st := StepState{
				Name:         "step",
				State:        stepRunning,
				ExitCode:     -1,
				Reason:       "",
				StartedAt:    "",
				FinishedAt:   "",
				NextLogSeq:   0,
				LogChunks:    0,
				LogSHA256:    "",
				LogNotStore:  false,
				Pid:          12345,
				PidStart:     "0123abcd-0000:42",
				BootID:       "0123abcd-0000",
				Sid:          12345,
				Reported:     false,
				CleanupMode:  "",
				SweepFailure: "",
			}
			change(&st)

			if err := st.validate(); !errors.Is(err, ErrStepState) {
				t.Fatalf("validate = %v, want ErrStepState", err)
			}
		})
	}
}

// TestRunStepRecordsOneRefusalWhenTheStateCannotBeRead proves that a read
// error of the state file at resume gives one audit refusal and no start.
func TestRunStepRecordsOneRefusalWhenTheStateCannotBeRead(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	r.store.fault = func(op string) error {
		if op == opLoad {
			return errIdentityRead
		}

		return nil
	}

	step := stepOf()

	res := r.runStep(t.Context(), &step)
	if res.exitCode != -1 || res.reason != errStepState.Error() {
		t.Fatalf("runStep = %+v, want the local state error", res)
	}

	if refusals := guardRefusals(t, r); refusals != 1 {
		t.Fatalf("refusals = %d, want one audit entry", refusals)
	}
}

// startingState returns the state that freshStep stores before the start.
func startingState() StepState {
	return StepState{
		Name: "step", State: stepStarting, ExitCode: -1, Reason: "", StartedAt: "2026-12-05T12:00:00Z",
		FinishedAt: "", NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0,
		PidStart: "", BootID: "", Sid: 0, Reported: false, CleanupMode: "", SweepFailure: "",
	}
}

// TestWaitStartedKillsARefusedProcessThatIsNotALeader proves that a process
// that is not the leader of its own group is killed when the launcher
// refuses it. It starts with no new session, so the signal to the group of
// its pid reaches nothing. The test uses the real kill and the real reads.
func TestWaitStartedKillsARefusedProcessThatIsNotALeader(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	if err := r.store.Store("step", startingState()); err != nil {
		t.Fatalf("store the starting state: %v", err)
	}

	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	cmd.SysProcAttr = nil

	t.Cleanup(func() { stopTestProcess(t, cmd) })

	if err := r.waitStarted("step", cmd); !errors.Is(err, errStepState) {
		t.Fatalf("waitStarted = %v, want errStepState", err)
	}

	if !waitEnded(t, cmd.Process.Pid) {
		t.Fatalf("the refused process %d still runs", cmd.Process.Pid)
	}
}

// TestStepStartsInItsOwnSession proves that a step process leads its own
// session and its own group, and that the stored state names both.
func TestStepStartsInItsOwnSession(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	if err := r.store.Store("step", startingState()); err != nil {
		t.Fatalf("store the starting state: %v", err)
	}

	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	cmd.SysProcAttr = sysProcAttr()

	t.Cleanup(func() { stopTestProcess(t, cmd) })

	if err := r.waitStarted("step", cmd); err != nil {
		t.Fatalf("waitStarted = %v", err)
	}

	pid := cmd.Process.Pid

	ident, err := readProcessIdentity(pid)
	if err != nil {
		t.Fatalf("read the identity: %v", err)
	}

	if ident.session != pid || ident.group != pid {
		t.Fatalf("pid %d is in session %d and group %d, want both %d", pid, ident.session, ident.group, pid)
	}

	got, err := r.store.Load("step")
	if err != nil {
		t.Fatalf("load the state: %v", err)
	}

	if got.Pid != pid || got.Sid != pid || got.State != stepRunning {
		t.Fatalf("stored pid %d, sid %d, state %q, want pid and sid %d, running", got.Pid, got.Sid, got.State, pid)
	}
}

// TestSignalFailureEndsTheStepClosedWithARecord proves that a signal that
// fails for a reason other than an empty group is kept, and that it gives a
// failed result and one audit record with the step name.
func TestSignalFailureEndsTheStepClosedWithARecord(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	r.kill = func(int, syscall.Signal) error { return syscall.EPERM }

	r.signalGroup(4242, syscall.SIGKILL)

	err := r.takeSignalErr()
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("takeSignalErr = %v, want EPERM", err)
	}

	if again := r.takeSignalErr(); again != nil {
		t.Fatalf("takeSignalErr again = %v, want nil: the first call clears it", again)
	}

	res := r.signalFailed(t.Context(), "step", err)
	if res.exitCode != -1 || res.reason != signalFailedReason {
		t.Fatalf("signalFailed = %+v, want exit code -1 and %q", res, signalFailedReason)
	}

	if n := guardRefusals(t, r); n != 1 {
		t.Fatalf("refusals = %d, want 1", n)
	}
}

// TestSignalOfAnEmptyGroupIsNoFailure proves that ESRCH is not a failure.
func TestSignalOfAnEmptyGroupIsNoFailure(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	r.kill = func(int, syscall.Signal) error { return syscall.ESRCH }

	r.signalGroup(4242, syscall.SIGKILL)

	if err := r.takeSignalErr(); err != nil {
		t.Fatalf("takeSignalErr = %v, want nil", err)
	}
}

// TestRefusedStartKeepsAFailedKillOfTheProcess proves that a failed kill of
// a refused process is kept for the record, also when the group signal
// works.
func TestRefusedStartKeepsAFailedKillOfTheProcess(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	r.kill = func(pid int, _ syscall.Signal) error {
		if pid > 0 {
			return syscall.EPERM
		}

		return nil
	}

	r.endRefused(4242)

	if err := r.takeSignalErr(); !errors.Is(err, syscall.EPERM) {
		t.Fatalf("takeSignalErr = %v, want EPERM", err)
	}
}

// TestEndOrphanReturnsAFailedSignal proves that the end of an orphan with a
// live leader fails closed when the signal fails.
func TestEndOrphanReturnsAFailedSignal(t *testing.T) {
	t.Parallel()

	ident := identOf(map[int]processIdentity{
		9998: {bootID: "0123abcd-0000", start: "100", group: 9998, session: 9998},
	}, nil)

	c, st := fakeOrphan(t, ident, membersOf())
	c.run.kill = func(int, syscall.Signal) error { return syscall.EPERM }

	if err := c.run.endOrphan(t.Context(), &st); !errors.Is(err, syscall.EPERM) {
		t.Fatalf("endOrphan = %v, want EPERM", err)
	}
}

// TestRunStepFailsClosedWhenTheFinalSignalFails proves that a step that
// ended on its own still fails closed, with one audit record, when the
// launcher cannot signal its group at the end.
func TestRunStepFailsClosedWhenTheFinalSignalFails(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	r.kill = func(int, syscall.Signal) error { return syscall.EPERM }

	step := stepOf()

	res := r.runStep(t.Context(), &step)
	if res.exitCode != -1 || res.reason != signalFailedReason {
		t.Fatalf("runStep = %+v, want exit code -1 and %q", res, signalFailedReason)
	}

	if n := guardRefusals(t, r); n != 1 {
		t.Fatalf("refusals = %d, want 1", n)
	}
}
