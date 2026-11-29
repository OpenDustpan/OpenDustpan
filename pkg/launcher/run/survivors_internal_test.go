package run

import (
	"errors"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"
	"time"
)

// TestEndOrphanSignalsOnlyTheSurvivorsOfTheGroup gives endOrphan the state of a
// step whose first process ended, and a fake host that lists the processes of
// its group. Only a process that started at the first process or after it, in
// the same boot, gets a SIGKILL, and it gets it as one process, never as a
// group. Each other case sends no signal and writes one audit entry.
func TestEndOrphanSignalsOnlyTheSurvivorsOfTheGroup(t *testing.T) {
	t.Parallel()

	const (
		boot  = "0123abcd-0000-0000-0000-000000000000"
		group = 4242
	)

	// procsAt is a fake host. The first process (ID group) gives startErr. A
	// member gives its start time in atKill, which the launcher reads just
	// before the signal; a member that atKill does not hold has ended.
	procsAt := func(bootID string, startErr error, members []groupMember, listErr error,
		atKill map[int]string,
	) processIdent {
		return processIdent{
			boot: func() (string, error) { return bootID, nil },
			start: func(pid int) (string, error) {
				if pid == group {
					return "", startErr
				}

				if ticks, ok := atKill[pid]; ok {
					return ticks, nil
				}

				return "", os.ErrNotExist
			},
			members: func(int) ([]groupMember, error) { return members, listErr },
		}
	}

	// procs is procsAt where each member still has its listed start time.
	procs := func(bootID string, startErr error, members []groupMember, listErr error) processIdent {
		atKill := make(map[int]string, len(members))
		for _, m := range members {
			atKill[m.pid] = m.ticks
		}

		return procsAt(bootID, startErr, members, listErr, atKill)
	}

	listed := []groupMember{{pid: 4243, ticks: "150"}, {pid: 4244, ticks: "160"}}

	tests := []struct {
		name     string
		pidStart string
		procs    processIdent
		want     []int
	}{
		{
			"members started after the first process", boot + "/100",
			procs(boot, os.ErrNotExist, []groupMember{{pid: 4243, ticks: "150"}, {pid: 4244, ticks: "100"}}, nil),
			[]int{4243, 4244},
		},
		{
			"a member that started before the first process", boot + "/100",
			procs(boot, os.ErrNotExist, []groupMember{{pid: 77, ticks: "99"}, {pid: 4243, ticks: "150"}}, nil),
			[]int{4243},
		},
		{
			"only members that started before the first process", boot + "/100",
			procs(boot, os.ErrNotExist, []groupMember{{pid: 77, ticks: "99"}}, nil), nil,
		},
		{
			"a member ID belongs to another process at the signal", boot + "/100",
			procsAt(boot, os.ErrNotExist, listed, nil, map[int]string{4243: "900", 4244: "160"}),
			[]int{4244},
		},
		{
			"each member ID belongs to another process at the signal", boot + "/100",
			procsAt(boot, os.ErrNotExist, listed, nil, map[int]string{4243: "900", 4244: "901"}), nil,
		},
		{
			"each member ended before the signal", boot + "/100",
			procsAt(boot, os.ErrNotExist, listed, nil, nil), nil,
		},
		{
			"another process has the ID of the group", boot + "/100",
			procs(boot, nil, []groupMember{{pid: 4243, ticks: "150"}}, nil), nil,
		},
		{
			"the host restarted", boot + "/100",
			procs("ffff", os.ErrNotExist, []groupMember{{pid: 4243, ticks: "150"}}, nil), nil,
		},
		{
			"no start identity", "",
			procs(boot, os.ErrNotExist, []groupMember{{pid: 4243, ticks: "150"}}, nil), nil,
		},
		{
			"hostile start identity", "../x/100",
			procs(boot, os.ErrNotExist, []groupMember{{pid: 4243, ticks: "150"}}, nil), nil,
		},
		{
			"member with a start time that is not a number", boot + "/100",
			procs(boot, os.ErrNotExist, []groupMember{{pid: 4243, ticks: "x"}}, nil), nil,
		},
		{
			"member with a process ID that is not positive", boot + "/100",
			procs(boot, os.ErrNotExist, []groupMember{{pid: 0, ticks: "150"}, {pid: -4242, ticks: "150"}}, nil), nil,
		},
		{
			"no member", boot + "/100",
			procs(boot, os.ErrNotExist, nil, nil), nil,
		},
		{
			"the list fails", boot + "/100",
			procs(boot, os.ErrNotExist, []groupMember{{pid: 4243, ticks: "150"}}, errRead), nil,
		},
		{
			"the host gives no list", boot + "/100",
			processIdent{
				boot:    func() (string, error) { return boot, nil },
				start:   func(int) (string, error) { return "", os.ErrNotExist },
				members: nil,
			},
			nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkEndOrphan(t, group, tt.pidStart, tt.procs, tt.want)
		})
	}
}

// checkEndOrphan runs endOrphan for a step whose first process had the ID pid
// and the start identity pidStart, and checks that exactly the processes want
// get a SIGKILL. With no process in want, it checks one audit entry.
func checkEndOrphan(t *testing.T, pid int, pidStart string, procs processIdent, want []int) {
	t.Helper()

	r, audit := guardRun("token")

	var calls []int

	r.kill = func(pid int, sig syscall.Signal) error {
		if sig != syscall.SIGKILL {
			t.Errorf("signal = %v, want SIGKILL", sig)
		}

		calls = append(calls, pid)

		return nil
	}

	st := StepState{
		Claim: guardClaim, Name: "build", State: StepRunning, ExitCode: -1, StartedAt: time.Time{},
		FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "", NextLogSeq: 0, Pid: pid,
		PidStart: pidStart, Reported: false,
	}

	r.endOrphan(t.Context(), st, procs)

	if !slices.Equal(calls, want) {
		t.Fatalf("signals to %v, want %v", calls, want)
	}

	if len(want) > 0 {
		if len(audit.steps) != 0 {
			t.Fatalf("audit = %v, want no entry", audit.steps)
		}

		return
	}

	wantAudit(t, audit)
}

// TestStillRunsFailsClosed sends hostile members straight to stillRuns, as if
// survivors did not check them. The fake host gives each process ID the empty
// start time, so only the guard of stillRuns can refuse them.
func TestStillRunsFailsClosed(t *testing.T) {
	t.Parallel()

	p := processIdent{
		boot:    func() (string, error) { return "boot", nil },
		start:   func(int) (string, error) { return "", nil },
		members: nil,
	}

	for _, m := range []groupMember{{pid: 0, ticks: ""}, {pid: -1, ticks: ""}, {pid: 4243, ticks: ""}} {
		if p.stillRuns(m) {
			t.Errorf("stillRuns(%+v) = true, want false", m)
		}
	}

	failing := processIdent{
		boot:    func() (string, error) { return "boot", nil },
		start:   func(int) (string, error) { return "150", errRead },
		members: nil,
	}

	if failing.stillRuns(groupMember{pid: 4243, ticks: "150"}) {
		t.Error("stillRuns with a read error = true, want false")
	}
}

// TestStillRunsRefusesAProcessIDThatIsNotPositive sends the IDs 0 and -1 with
// the start time 150 to stillRuns. The fake host gives that start time for each
// ID, so only the ID guard can refuse them.
func TestStillRunsRefusesAProcessIDThatIsNotPositive(t *testing.T) {
	t.Parallel()

	p := processIdent{
		boot:    func() (string, error) { return "boot", nil },
		start:   func(int) (string, error) { return "150", nil },
		members: nil,
	}

	for _, pid := range []int{0, -1} {
		if p.stillRuns(groupMember{pid: pid, ticks: "150"}) {
			t.Errorf("stillRuns(pid %d) = true, want false", pid)
		}
	}

	if !p.stillRuns(groupMember{pid: 4243, ticks: "150"}) {
		t.Error("stillRuns(pid 4243) = false, want true")
	}
}

// TestSurvivorsRefuseAMemberWithAProcessIDThatIsNotPositive calls survivors
// directly with a list that holds members with the IDs 0 and -4242 and a valid
// start time, as if the host listed them. The ID guard alone must drop them.
func TestSurvivorsRefuseAMemberWithAProcessIDThatIsNotPositive(t *testing.T) {
	t.Parallel()

	const boot = "0123abcd-0000-0000-0000-000000000000"

	p := processIdent{
		boot:  func() (string, error) { return boot, nil },
		start: func(int) (string, error) { return "", os.ErrNotExist },
		members: func(int) ([]groupMember, error) {
			return []groupMember{{pid: 0, ticks: "150"}, {pid: -4242, ticks: "150"}, {pid: 4243, ticks: "150"}}, nil
		},
	}

	got, why := p.survivors(4242, boot+"/100")
	if why != "" || len(got) != 1 || got[0].pid != 4243 {
		t.Fatalf("survivors = %v, %q; want only the member 4243", got, why)
	}
}

// TestKillProcessRefusesAProcessIDThatIsNotPositive sends the IDs 0 and -1
// straight to killProcess, as if survivors did not check them. A kill of the
// ID 0 signals the group of the caller, and a kill of -1 signals each process
// that the caller may signal. The signal function is a fake.
func TestKillProcessRefusesAProcessIDThatIsNotPositive(t *testing.T) {
	t.Parallel()

	r, _ := guardRun("token")

	var calls []int

	r.kill = func(pid int, _ syscall.Signal) error {
		calls = append(calls, pid)

		return nil
	}

	r.killProcess(0)
	r.killProcess(-1)

	if len(calls) != 0 {
		t.Fatalf("killProcess signaled %v, want no call", calls)
	}
}

// TestProcGroupMembersListsOnlyTheGroup starts two real processes, each in its
// own group, and lists the members of the first group. The list holds the
// first process and not the second: a process of another group is never a
// survivor of the step.
func TestProcGroupMembersListsOnlyTheGroup(t *testing.T) {
	t.Parallel()

	start := func() *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), "sleep", "30")
		attr := new(syscall.SysProcAttr)
		attr.Setpgid = true
		cmd.SysProcAttr = attr

		if err := cmd.Start(); err != nil {
			t.Fatalf("start the process: %v", err)
		}

		t.Cleanup(func() {
			if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				t.Errorf("kill the process: %v", err)
			}

			var exit *exec.ExitError
			if err := cmd.Wait(); err != nil && !errors.As(err, &exit) {
				t.Errorf("wait for the process: %v", err)
			}
		})

		return cmd
	}

	mine, other := start(), start()

	members, err := procGroupMembers(mine.Process.Pid)
	if err != nil {
		t.Skipf("the host gives no /proc listing: %v", err)
	}

	pids := make([]int, 0, len(members))

	for _, m := range members {
		pids = append(pids, m.pid)
	}

	if !slices.Equal(pids, []int{mine.Process.Pid}) {
		t.Fatalf("members = %v, want only %d and not %d", pids, mine.Process.Pid, other.Process.Pid)
	}

	ticks, err := procStartTicks(mine.Process.Pid)
	if err != nil || members[0].ticks != ticks {
		t.Fatalf("start time of the member = %q, want %q (%v)", members[0].ticks, ticks, err)
	}
}

// TestStatGroupAndStartFailsClosed sends hostile content of a stat file
// straight to the parser.
func TestStatGroupAndStartFailsClosed(t *testing.T) {
	t.Parallel()

	const (
		tail   = "4242 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 150 0"
		fields = "S 1 4242 " + tail
	)

	tests := []struct {
		name      string
		data      string
		wantGroup int
		wantTicks string
		wantErr   bool
	}{
		{"valid", "4243 (sleep) " + fields, 4242, "150", false},
		{"name with a bracket and spaces", "4243 (a) b (c) " + fields, 4242, "150", false},
		{"no name", "4243 sleep " + fields, 0, "", true},
		{"too few fields", "4243 (sleep) S 1", 0, "", true},
		{"group that is not a number", "4243 (sleep) S 1 x " + tail, 0, "", true},
		{"empty", "", 0, "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			group, ticks, err := statGroupAndStart([]byte(tt.data))
			if (err != nil) != tt.wantErr || group != tt.wantGroup || ticks != tt.wantTicks {
				t.Fatalf("statGroupAndStart = %d, %q, %v; want %d, %q, error %t",
					group, ticks, err, tt.wantGroup, tt.wantTicks, tt.wantErr)
			}
		})
	}
}
