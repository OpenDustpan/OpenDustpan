package run

import (
	"errors"
	"os"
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

	if err := c.run.endOrphan(&st); !errors.Is(err, ErrStepState) {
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

			if err := c.run.endOrphan(&st); !errors.Is(err, ErrStepState) {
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

	if err := c.run.endOrphan(&st); !errors.Is(err, ErrStepState) {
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

	if err := c.run.endOrphan(&st); err != nil {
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

	if err := c.run.endOrphan(&st); !errors.Is(err, ErrStepState) {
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

	if err := c.run.endOrphan(&st); !errors.Is(err, ErrStepState) {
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

	if err := c.run.endOrphan(&st); err != nil {
		t.Fatalf("endOrphan = %v", err)
	}

	if pids := c.rec.pids; len(pids) != 1 || pids[0] != -9998 {
		t.Fatalf("kill pids = %v, want [-9998]", pids)
	}
}

// TestValidateRefusesASessionThatIsNotThePid proves that a running state
// whose session is not its pid is not valid, and that a state in another
// state with a negative session is not valid.
func TestValidateRefusesASessionThatIsNotThePid(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*StepState){
		"running with another session": func(st *StepState) { st.Sid = 777 },
		"done with a negative session": func(st *StepState) { st.State = stepDone; st.Sid = -1 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			st := StepState{
				Name: "step", State: stepRunning, ExitCode: -1, Reason: "", StartedAt: "", FinishedAt: "",
				NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 12345,
				PidStart: "0123abcd-0000:42", BootID: "0123abcd-0000", Sid: 12345, Reported: false,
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
