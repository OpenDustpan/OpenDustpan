package run

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// recordingAudit is the test double of StepAudit of the internal tests.
type recordingAudit struct {
	mu     sync.Mutex
	claims []string
	steps  []string
}

func (a *recordingAudit) RecordStepRefusal(_ context.Context, claim, step, _ string) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.claims = append(a.claims, claim)
	a.steps = append(a.steps, step)

	return nil
}

// guardClaim is the claim key of the session that guardRun returns.
const guardClaim = "job-1.plan"

// guardRun returns a run with an open session of the claim job-1 and the
// handoff token handoff, and its audit.
func guardRun(handoff string) (*phaseRun, *recordingAudit) {
	audit := &recordingAudit{mu: sync.Mutex{}, claims: nil, steps: nil}

	cfg := new(Config)
	cfg.Handoff, cfg.Audit = handoff, audit

	sess := new(session.Session)
	sess.Assignment.Job, sess.Assignment.Phase = "job-1", "plan"

	return &phaseRun{
		cfg: cfg, log: slog.New(slog.DiscardHandler), sess: sess, profile: "", mu: sync.Mutex{},
		lost: false, canceled: false, events: make(chan struct{}, 1), checkout: "", home: "", tmp: "",
		steps: nil, kill: syscall.Kill,
	}, audit
}

// TestAuthorizeClaimAtUseDenies sends each hostile case straight to the
// claim check, as if the server answered and every other check passed.
func TestAuthorizeClaimAtUseDenies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		handoff string
		noSess  bool
		lost    bool
		step    string
		where   string
	}{
		{name: "lost claim", handoff: "token", noSess: false, lost: true, step: "build", where: "stream"},
		{name: "no session", handoff: "token", noSess: true, lost: false, step: "build", where: "open"},
		{name: "no handoff token", handoff: "", noSess: false, lost: false, step: "build", where: "exit"},
		{name: "hostile step name", handoff: "token", noSess: false, lost: false, step: "../build", where: "open"},
		{name: "unknown use point", handoff: "token", noSess: false, lost: false, step: "build", where: "read"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, _ := guardRun(tt.handoff)
			if tt.noSess {
				r.sess = nil
			}

			if tt.lost {
				r.markLost()
			}

			err := r.authorizeClaimAtUse(t.Context(), guardClaim, tt.step, tt.where)
			if !errors.Is(err, session.ErrClaimLost) {
				t.Fatalf("authorizeClaimAtUse = %v, want ErrClaimLost", err)
			}
		})
	}

	r, _ := guardRun("token")
	for _, where := range []string{"open", "stream", "exit"} {
		if err := r.authorizeClaimAtUse(t.Context(), guardClaim, "build", where); err != nil {
			t.Errorf("authorizeClaimAtUse(%s) of a held claim = %v, want nil", where, err)
		}
	}
}

// TestStepUsePointsCheckTheClaim calls open, stream and exit of a step on a
// run whose handoff token cannot own the claim. The session has no client,
// so a call that skips the claim check fails the test: no step process
// starts and no request leaves the launcher. Each refusal has an audit
// entry.
func TestStepUsePointsCheckTheClaim(t *testing.T) {
	t.Parallel()

	t.Run("open", func(t *testing.T) {
		t.Parallel()

		marker := filepath.Join(t.TempDir(), "started")
		r, audit := guardRun("")

		var step protocol.Step

		step.Name, step.Role, step.Args = "build", string(job.RoleHook), []string{"touch", marker}

		started := false
		res, _ := r.StartStep(t.Context(), guardClaim, &step, func(int) error {
			started = true

			return nil
		})

		if res.reason != claimLostReason || res.exitCode != -1 || !r.isLost() {
			t.Fatalf("StartStep = %+v, want the claim lost and no exit code", res)
		}

		if _, err := os.Stat(marker); err == nil || started {
			t.Fatal("the step started with a token that cannot own the claim")
		}

		wantAudit(t, audit)
	})

	t.Run("stream", func(t *testing.T) {
		t.Parallel()

		r, audit := guardRun("")
		put := r.streamChunk(t.Context(), guardClaim, "build")
		if err := put(0, []byte("x")); !errors.Is(err, session.ErrClaimLost) {
			t.Fatalf("stream = %v, want ErrClaimLost", err)
		}

		wantAudit(t, audit)
	})

	t.Run("exit", func(t *testing.T) {
		t.Parallel()

		r, audit := guardRun("")

		var end protocol.StepEnd

		if err := r.ReportExit(t.Context(), guardClaim, "build", end); !errors.Is(err, session.ErrClaimLost) {
			t.Fatalf("ReportExit = %v, want ErrClaimLost", err)
		}

		wantAudit(t, audit)
	})
}

// TestStepUsePointsRefuseAnotherClaim sends a step of another claim than the
// claim of the session to open, stream and exit. The session has no client,
// so a call that skips the claim comparison would start a process or send a
// request. Each refusal has an audit entry.
func TestStepUsePointsRefuseAnotherClaim(t *testing.T) {
	t.Parallel()

	const other = "job-2.plan"

	t.Run("open", func(t *testing.T) {
		t.Parallel()

		marker := filepath.Join(t.TempDir(), "started")
		r, audit := guardRun("token")

		var step protocol.Step

		step.Name, step.Role, step.Args = "build", string(job.RoleHook), []string{"touch", marker}

		res, _ := r.StartStep(t.Context(), other, &step, func(int) error { return nil })
		if res.reason != claimLostReason || res.exitCode != -1 {
			t.Fatalf("StartStep = %+v, want the claim lost and no exit code", res)
		}

		if _, err := os.Stat(marker); err == nil {
			t.Fatal("the step of another claim started")
		}

		wantAudit(t, audit)
	})

	t.Run("stream", func(t *testing.T) {
		t.Parallel()

		r, audit := guardRun("token")
		put := r.streamChunk(t.Context(), other, "build")
		if err := put(0, []byte("x")); !errors.Is(err, session.ErrClaimLost) {
			t.Fatalf("stream = %v, want ErrClaimLost", err)
		}

		wantAudit(t, audit)
	})

	t.Run("exit", func(t *testing.T) {
		t.Parallel()

		r, audit := guardRun("token")

		var end protocol.StepEnd

		if err := r.ReportExit(t.Context(), other, "build", end); !errors.Is(err, session.ErrClaimLost) {
			t.Fatalf("ReportExit = %v, want ErrClaimLost", err)
		}

		wantAudit(t, audit)
	})
}

// TestStreamChunkRefusesALargeChunk sends a chunk of MaxChunkSize+1 bytes
// straight to the upload, as if StartStep and Run did not check the size. The
// session has no client, so a send would fail the test with another error.
func TestStreamChunkRefusesALargeChunk(t *testing.T) {
	t.Parallel()

	r, audit := guardRun("token")
	put := r.streamChunk(t.Context(), guardClaim, "build")

	err := put(0, make([]byte, MaxChunkSize+1))
	if !errors.Is(err, ErrStepRefused) {
		t.Fatalf("put of %d bytes = %v, want ErrStepRefused", MaxChunkSize+1, err)
	}

	wantAudit(t, audit)
}

// TestStartStepRefusesALargeChunkSize calls StartStep with a chunk size of
// MaxChunkSize+1, as if Run did not check the configuration. No process
// starts and the refusal has an audit entry.
func TestStartStepRefusesALargeChunkSize(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "started")
	r, audit := guardRun("token")
	r.cfg.ChunkSize = MaxChunkSize + 1

	var step protocol.Step

	step.Name, step.Role, step.Args = "build", string(job.RoleHook), []string{"touch", marker}

	started := false
	res, _ := r.StartStep(t.Context(), guardClaim, &step, func(int) error {
		started = true

		return nil
	})

	if res.exitCode != -1 || !strings.Contains(res.reason, "above") {
		t.Fatalf("StartStep = %+v, want a refusal of the chunk size", res)
	}

	if _, err := os.Stat(marker); err == nil || started {
		t.Fatal("the step started with a chunk size above the cap")
	}

	wantAudit(t, audit)
}

// TestRunStepRefusesAHostileName sends a step with a hostile name straight to
// runStep, as if the server and the session client did not check it. No
// process starts and no state file is written. The refusal has one audit
// entry, which names the fixed label and not the hostile name.
func TestRunStepRefusesAHostileName(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"../build", "a/b", "", "Build"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			marker := filepath.Join(t.TempDir(), "started")
			dir := t.TempDir()
			r, audit := guardRun("token")
			r.steps = internalStore(t, dir)

			var step protocol.Step

			step.Name, step.Role, step.Args = name, string(job.RoleHook), []string{"touch", marker}

			res := r.runStep(t.Context(), &step)
			if res.exitCode != -1 || res.reason != "the step name is not valid" {
				t.Fatalf("runStep = %+v, want a refusal of the step name", res)
			}

			if _, err := os.Stat(marker); err == nil {
				t.Fatal("the step with a hostile name started")
			}

			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("step state directory = %v, %v; want no file", entries, err)
			}

			wantAuditOf(t, audit, guardClaim, invalidStepLabel)
		})
	}
}

// TestRunStepRefusesAHostileClaim sends a step of a session whose job ID or
// phase is hostile straight to runStep, as if the server did not check the
// assignment. No process starts, no state file is written, and the refusal
// has an audit entry.
func TestRunStepRefusesAHostileClaim(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, job, phase string }{
		{"hostile job ID", "../x", "plan"},
		{"hostile phase", "job-1", "../x"},
		{"empty phase", "job-1", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			marker := filepath.Join(t.TempDir(), "started")
			dir := t.TempDir()
			r, audit := guardRun("token")
			r.steps = internalStore(t, dir)
			r.sess.Assignment.Job, r.sess.Assignment.Phase = tt.job, tt.phase

			var step protocol.Step

			step.Name, step.Role, step.Args = "build", string(job.RoleHook), []string{"touch", marker}

			res := r.runStep(t.Context(), &step)
			if res.exitCode != -1 || res.reason != "the claim of the step has no valid job ID and phase" {
				t.Fatalf("runStep = %+v, want a refusal of the claim", res)
			}

			if _, err := os.Stat(marker); err == nil {
				t.Fatal("the step of a hostile claim started")
			}

			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("step state directory = %v, %v; want no file", entries, err)
			}

			wantAudit(t, audit)
		})
	}
}

// TestKillGroupRefusesAProcessIDThatIsNotPositive sends the process IDs 0 and
// the negative ID of this process straight to killGroup, as if endOrphan and
// the step state did not check them. The kill of the ID 0 would signal the
// process group of this test, and the kill of a negative ID would signal
// this process. The test uses SIGWINCH, whose default action is to ignore
// it, so that a removed check fails the test and ends no other process.
// The signal function is a fake that records each call: no real signal goes
// to this process.
func TestKillGroupRefusesAProcessIDThatIsNotPositive(t *testing.T) {
	t.Parallel()

	r, _ := guardRun("token")

	var calls []int

	r.kill = func(pid int, _ syscall.Signal) error {
		calls = append(calls, pid)

		return nil
	}

	r.killGroup(0, syscall.SIGWINCH)
	r.killGroup(-os.Getpid(), syscall.SIGWINCH)

	if len(calls) != 0 {
		t.Fatalf("killGroup signaled %v, want no call for a process ID that is not positive", calls)
	}
}

// TestKillGroupSignalsTheProcessGroup checks that a valid process ID reaches
// the signal function as the negative ID of its group.
func TestKillGroupSignalsTheProcessGroup(t *testing.T) {
	t.Parallel()

	r, _ := guardRun("token")

	var (
		gotPID int
		gotSig syscall.Signal
	)

	r.kill = func(pid int, sig syscall.Signal) error {
		gotPID, gotSig = pid, sig

		return nil
	}

	r.killGroup(4242, syscall.SIGKILL)

	if gotPID != -4242 || gotSig != syscall.SIGKILL {
		t.Fatalf("signal function got %d, %v; want -4242, SIGKILL", gotPID, gotSig)
	}
}

// errSaveFailed is the error of an onStart that cannot store the process ID.
var errSaveFailed = errors.New("save failed")

// TestWaitStartedEndsTheGroupWhenOnStartFails starts a real process in its
// own group and gives waitStarted an onStart that fails, as if the step state
// could not store the process ID. The signal function records each call and
// then sends the signal. The first call is SIGKILL to the group of the
// process, and the step fails.
func TestWaitStartedEndsTheGroupWhenOnStartFails(t *testing.T) {
	t.Parallel()

	r, audit := guardRun("token")

	type call struct {
		pid int
		sig syscall.Signal
	}

	var calls []call

	r.kill = func(pid int, sig syscall.Signal) error {
		calls = append(calls, call{pid: pid, sig: sig})

		return syscall.Kill(pid, sig)
	}

	cmd := exec.CommandContext(t.Context(), "sleep", "30")
	attr := new(syscall.SysProcAttr)
	attr.Setpgid = true
	cmd.SysProcAttr = attr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start the process: %v", err)
	}

	var step protocol.Step

	step.Name = "build"

	var buf bytes.Buffer

	r.log = slog.New(slog.NewTextHandler(&buf, nil))

	res := r.waitStarted(t.Context(), cmd, &step, func(int) error { return errSaveFailed })
	if res.exitCode != -1 || res.reason != "the local step state could not be stored" {
		t.Fatalf("waitStarted = %+v, want the step failed on the step state", res)
	}

	if len(calls) == 0 || calls[0] != (call{pid: -cmd.Process.Pid, sig: syscall.SIGKILL}) {
		t.Fatalf("signals = %v, want SIGKILL to the group %d first", calls, -cmd.Process.Pid)
	}

	// A local state file I/O failure is log-only: one log line, no audit.
	if lines := strings.Count(buf.String(), "write the step state"); lines != 1 {
		t.Fatalf("log = %q, want one line for the failed write", buf.String())
	}

	audit.mu.Lock()
	defer audit.mu.Unlock()

	if len(audit.steps) != 0 {
		t.Fatalf("audit = %v, want no entry for a local state file failure", audit.steps)
	}
}

// errRead is the error of a read of the host that fails in a test.
var errRead = errors.New("read failed")

// TestOwnsGroupFailsClosed sends each start identity straight to the check
// before a restart kill, as if Load did not check the state file.
func TestOwnsGroupFailsClosed(t *testing.T) {
	t.Parallel()

	const boot = "0123abcd-0000-0000-0000-000000000000"

	procs := func(bootErr, startErr error, ticks string) processIdent {
		return processIdent{
			boot:    func() (string, error) { return boot, bootErr },
			start:   func(int) (string, error) { return ticks, startErr },
			members: nil,
		}
	}

	tests := []struct {
		name   string
		pid    int
		stored string
		procs  processIdent
		want   bool
	}{
		{"same process", 42, boot + "/100", procs(nil, nil, "100"), true},
		{"first process ended, same boot", 42, boot + "/100", procs(nil, os.ErrNotExist, ""), false},
		{"another process has the ID", 42, boot + "/100", procs(nil, nil, "200"), false},
		{"host restarted", 42, "ffff/100", procs(nil, nil, "100"), false},
		{"no start identity", 42, "", procs(nil, nil, "100"), false},
		{"hostile start identity", 42, "../x/100", procs(nil, nil, "100"), false},
		{"no process ID", 0, boot + "/100", procs(nil, nil, "100"), false},
		{"negative process ID", -1, boot + "/100", procs(nil, nil, "100"), false},
		{"boot ID read fails", 42, boot + "/100", procs(errRead, nil, "100"), false},
		{"start time read fails", 42, boot + "/100", procs(nil, errRead, ""), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got, why := tt.procs.ownsGroup(tt.pid, tt.stored); got != tt.want || got == (why != "") {
				t.Fatalf("ownsGroup = %t, %q; want %t", got, why, tt.want)
			}
		})
	}
}

// TestEndOrphanSignalsOnlyTheGroupOfTheStep gives endOrphan the state of a
// running step and a fake host, as after a restart of the launcher. The
// signal function records each call: no real signal is sent. The group gets
// one SIGKILL only when the host shows that it is still the group of the
// step. Each other case sends no signal and writes one audit entry.
func TestEndOrphanSignalsOnlyTheGroupOfTheStep(t *testing.T) {
	t.Parallel()

	const boot = "0123abcd-0000-0000-0000-000000000000"

	procs := func(bootID, ticks string, startErr error) processIdent {
		return processIdent{
			boot:    func() (string, error) { return bootID, nil },
			start:   func(int) (string, error) { return ticks, startErr },
			members: nil,
		}
	}

	tests := []struct {
		name     string
		pidStart string
		procs    processIdent
		wantKill bool
	}{
		{"same process", boot + "/100", procs(boot, "100", nil), true},
		{"another process has the ID", boot + "/100", procs(boot, "200", nil), false},
		{"host restarted", boot + "/100", procs("ffff", "100", nil), false},
		{"no start identity", "", procs(boot, "100", nil), false},
		{"first process ended", boot + "/100", procs(boot, "", os.ErrNotExist), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, audit := guardRun("token")

			type call struct {
				pid int
				sig syscall.Signal
			}

			var calls []call

			r.kill = func(pid int, sig syscall.Signal) error {
				calls = append(calls, call{pid: pid, sig: sig})

				return nil
			}

			st := StepState{
				Claim: guardClaim, Name: "build", State: StepRunning, ExitCode: -1, StartedAt: time.Time{},
				FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "", NextLogSeq: 0, Pid: 4242,
				PidStart: tt.pidStart, Reported: false,
			}

			r.endOrphan(t.Context(), st, tt.procs)

			if tt.wantKill {
				if len(calls) != 1 || calls[0] != (call{pid: -4242, sig: syscall.SIGKILL}) || len(audit.steps) != 0 {
					t.Fatalf("signals = %v, audit = %v; want one SIGKILL to -4242 and no audit", calls, audit.steps)
				}

				return
			}

			if len(calls) != 0 {
				t.Fatalf("signals = %v, want none for a group that is not the group of the step", calls)
			}

			wantAudit(t, audit)
		})
	}
}

// TestEndOrphanSignalsTheGroupWithTheHostIdentity gives endOrphan the real
// start identity of this test process, as the state of a step that still runs
// after a restart. The signal function is a fake that records each call, so
// that the test signals no process and waits for none. The group gets one
// SIGKILL and the audit stays empty; with the start identity of another
// process the group gets no signal.
func TestEndOrphanSignalsTheGroupWithTheHostIdentity(t *testing.T) {
	t.Parallel()

	pid := os.Getpid()

	identity, err := hostProcesses().identity(pid)
	if errors.Is(err, errProcessStartUnknown) {
		t.Skip("the host has no /proc file system")
	}

	if err != nil {
		t.Fatalf("identity = %v", err)
	}

	tests := []struct {
		name     string
		pidStart string
		wantKill bool
	}{
		{"identity of the process", identity, true},
		{"identity of another start time", identity + "0", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, audit := guardRun("token")

			var signals []syscall.Signal

			var groups []int

			r.kill = func(group int, sig syscall.Signal) error {
				groups, signals = append(groups, group), append(signals, sig)

				return nil
			}

			st := StepState{
				Claim: guardClaim, Name: "build", State: StepRunning, ExitCode: -1, StartedAt: time.Time{},
				FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "", NextLogSeq: 0, Pid: pid,
				PidStart: tt.pidStart, Reported: false,
			}

			r.endOrphan(t.Context(), st, hostProcesses())

			if !tt.wantKill {
				if len(groups) != 0 {
					t.Fatalf("groups = %v, want no signal", groups)
				}

				wantAudit(t, audit)

				return
			}

			if len(groups) != 1 || groups[0] != -pid || signals[0] != syscall.SIGKILL || len(audit.steps) != 0 {
				t.Fatalf("groups = %v, signals = %v, audit = %v; want one SIGKILL to -%d and no audit",
					groups, signals, audit.steps, pid)
			}
		})
	}
}

// TestHostProcessesReadsThisProcess checks that the start identity of the
// test process has the form that the step state accepts and does not change.
func TestHostProcessesReadsThisProcess(t *testing.T) {
	t.Parallel()

	first, err := hostProcesses().identity(os.Getpid())
	if errors.Is(err, errProcessStartUnknown) {
		t.Skip("the host has no /proc file system")
	}

	if err != nil || !validPidStart(first) || first == "" {
		t.Fatalf("identity = %q, %v; want a valid start identity", first, err)
	}

	if again, err := hostProcesses().identity(os.Getpid()); err != nil || again != first {
		t.Fatalf("identity again = %q, %v; want %q", again, err, first)
	}

	if owns, why := hostProcesses().ownsGroup(os.Getpid(), first); !owns {
		t.Fatalf("ownsGroup of this process = false, %q", why)
	}
}

// TestLogSinkContinuesFromTheStoredSequence stores a state whose next log
// sequence is 5, as after a broken stream, and sends two chunks through a new
// sink, whose own count starts at 0. The chunks go to the sequences 5 and 6
// that the state names, and the state moves on after each one.
func TestLogSinkContinuesFromTheStoredSequence(t *testing.T) {
	t.Parallel()

	r, _ := guardRun("token")
	r.cfg.ChunkSize = 4
	r.steps = internalStore(t, t.TempDir())

	st := StepState{
		Claim: guardClaim, Name: "build", State: StepRunning, ExitCode: -1, StartedAt: time.Time{},
		FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "", NextLogSeq: 5, Pid: 0, PidStart: "", Reported: false,
	}
	if err := r.steps.Save(st); err != nil {
		t.Fatalf("save: %v", err)
	}

	var seqs []int

	logs := newLogSink(t.Context(), r, guardClaim, "build")
	logs.put = func(seq int, _ []byte) error {
		seqs = append(seqs, seq)

		return nil
	}

	if err := logs.add([]byte("aaaabbbb")); err != nil {
		t.Fatalf("add: %v", err)
	}

	logs.finish()

	if !slices.Equal(seqs, []int{5, 6}) || logs.failure() != nil {
		t.Fatalf("sequences = %v, failure %v; want [5 6] and no failure", seqs, logs.failure())
	}

	got, err := r.steps.Load(guardClaim, "build")
	if err != nil || got.NextLogSeq != 7 || got.LogChunks != 2 || got.LogSHA256 != hexSum("aaaabbbb") {
		t.Fatalf("state = %+v, %v; want the next sequence 7, 2 chunks and the sum of the two chunks", got, err)
	}
}

// hexSum returns the hex SHA-256 of s.
func hexSum(s string) string {
	h := sha256.Sum256([]byte(s))

	return hex.EncodeToString(h[:])
}

// TestLogSinkRefusesAStateWithAnotherChunkCount stores a state that holds 2
// chunks and sends a chunk through a new sink, whose running SHA-256 covers no
// chunk. The sink sends no chunk, fails the log, and leaves the state as it
// was, so that the count and the sum of the state stay in agreement.
func TestLogSinkRefusesAStateWithAnotherChunkCount(t *testing.T) {
	t.Parallel()

	r, _ := guardRun("token")
	r.cfg.ChunkSize = 4
	r.steps = internalStore(t, t.TempDir())

	st := StepState{
		Claim: guardClaim, Name: "build", State: StepRunning, ExitCode: -1, StartedAt: time.Time{},
		FinishedAt: time.Time{}, LogChunks: 2, LogSHA256: hexSum("aaaabbbb"), NextLogSeq: 2, Pid: 0, PidStart: "",
		Reported: false,
	}
	if err := r.steps.Save(st); err != nil {
		t.Fatalf("save: %v", err)
	}

	puts := 0

	logs := newLogSink(t.Context(), r, guardClaim, "build")
	logs.put = func(int, []byte) error {
		puts++

		return nil
	}

	if err := logs.add([]byte("cccc")); err != nil {
		t.Fatalf("add: %v", err)
	}

	logs.finish()

	if puts != 0 || !errors.Is(logs.failure(), errLogCountMismatch) {
		t.Fatalf("puts = %d, failure %v; want 0 and %v", puts, logs.failure(), errLogCountMismatch)
	}

	got, err := r.steps.Load(guardClaim, "build")
	if err != nil || got.NextLogSeq != 2 || got.LogChunks != 2 || got.LogSHA256 != hexSum("aaaabbbb") {
		t.Fatalf("state = %+v, %v; want the stored state", got, err)
	}
}

// errStreamBroken is the error of an upload of a stream that stays broken.
var errStreamBroken = errors.New("stream broken")

// TestLogSinkFailsAStreamThatStaysBroken sends maxPendingChunks+1 chunks
// through a sink whose upload always fails. The first chunk breaks the
// stream, the next chunks wait in the queue, and the chunk above the queue
// limit fails the log. A flush after that sends no chunk again.
func TestLogSinkFailsAStreamThatStaysBroken(t *testing.T) {
	t.Parallel()

	r, _ := guardRun("token")
	r.cfg.ChunkSize = 4
	r.steps = internalStore(t, t.TempDir())

	st := StepState{
		Claim: guardClaim, Name: "build", State: StepRunning, ExitCode: -1, StartedAt: time.Time{},
		FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "", NextLogSeq: 0, Pid: 0, PidStart: "", Reported: false,
	}
	if err := r.steps.Save(st); err != nil {
		t.Fatalf("save: %v", err)
	}

	puts := 0

	logs := newLogSink(t.Context(), r, guardClaim, "build")
	logs.put = func(int, []byte) error {
		puts++

		return errStreamBroken
	}

	for range maxPendingChunks + 1 {
		if err := logs.add([]byte("aaaa")); err != nil {
			t.Fatalf("add: %v", err)
		}
	}

	if err := logs.failure(); !errors.Is(err, errLogNotStored) {
		t.Fatalf("failure after %d chunks = %v, want errLogNotStored", maxPendingChunks+1, err)
	}

	logs.flush()

	if puts != 1 {
		t.Fatalf("puts = %d, want 1: no upload after the log failed", puts)
	}
}

// wantAudit checks that audit holds one refusal of the step build.
func wantAudit(t *testing.T, audit *recordingAudit) {
	t.Helper()

	audit.mu.Lock()
	defer audit.mu.Unlock()

	if len(audit.steps) != 1 || audit.steps[0] != "build" {
		t.Fatalf("audit = %v, want one refusal of build", audit.steps)
	}
}

// wantAuditOf checks that audit holds one refusal of claim and step.
func wantAuditOf(t *testing.T, audit *recordingAudit, claim, step string) {
	t.Helper()

	audit.mu.Lock()
	defer audit.mu.Unlock()

	if len(audit.steps) != 1 || audit.claims[0] != claim || audit.steps[0] != step {
		t.Fatalf("audit = %v %v, want one refusal of %s %s", audit.claims, audit.steps, claim, step)
	}
}

// TestStartStepRefusesAHandoffItCannotMask gives StartStep a handoff token
// that is longer than the masker can hold, as if Run did not check it. The
// step does not start, because its output could show the token, and the
// refusal has one audit entry.
func TestStartStepRefusesAHandoffItCannotMask(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "started")
	r, audit := guardRun(strings.Repeat("a", launcher.MaxMaskLen+1))

	var step protocol.Step

	step.Name, step.Role, step.Args = "build", string(job.RoleHook), []string{"touch", marker}

	started := false
	res, _ := r.StartStep(t.Context(), guardClaim, &step, func(int) error {
		started = true

		return nil
	})

	if res.exitCode != -1 || res.reason != "the launcher cannot mask the secrets of the step" {
		t.Fatalf("StartStep = %+v, want the step refused before start", res)
	}

	if _, err := os.Stat(marker); err == nil || started {
		t.Fatal("the step started with a handoff token that the masker cannot hold")
	}

	wantAudit(t, audit)
}

// TestRecordStepRefusalNeedsAClaim sends a refusal with no claim or with a
// hostile step name straight to recordStepRefusal, as if runStep did not
// check them. Each refusal has one audit entry, which names a fixed label in
// place of the value that is not valid.
func TestRecordStepRefusalNeedsAClaim(t *testing.T) {
	t.Parallel()

	r, audit := guardRun("token")
	r.sess.Assignment.Job = ""
	r.recordStepRefusal(t.Context(), "build", "refused")
	wantAuditOf(t, audit, invalidClaimLabel, "build")

	r2, audit2 := guardRun("token")
	r2.recordStepRefusal(t.Context(), "../build", "refused")
	wantAuditOf(t, audit2, guardClaim, invalidStepLabel)

	r4, audit4 := guardRun("token")
	r4.sess.Assignment.Job = "../x"
	r4.recordStepRefusal(t.Context(), "build", "refused")
	wantAuditOf(t, audit4, invalidClaimLabel, "build")

	// A hostile phase never reaches the record either.
	r7, audit7 := guardRun("token")
	r7.sess.Assignment.Phase = "../x"
	r7.recordStepRefusal(t.Context(), "build", "refused")
	wantAuditOf(t, audit7, invalidClaimLabel, "build")

	// The record names the claim key of the phase, so that two phases of
	// one job write two different claims.
	r3, audit3 := guardRun("token")
	r3.recordStepRefusal(t.Context(), "build", "refused")
	wantAuditOf(t, audit3, guardClaim, "build")

	r8, audit8 := guardRun("token")
	r8.sess.Assignment.Phase = "apply"
	r8.recordStepRefusal(t.Context(), "build", "refused")
	wantAuditOf(t, audit8, "job-1.apply", "build")

	// A run with no session has no claim: the refusal has one audit entry
	// that names the fixed claim label.
	r6, audit6 := guardRun("token")
	r6.sess = nil
	r6.recordStepRefusal(t.Context(), "build", "refused")
	wantAuditOf(t, audit6, invalidClaimLabel, "build")

	// A run with no audit does not panic: the refusal goes to the launcher
	// log.
	r5, _ := guardRun("token")

	var buf bytes.Buffer

	r5.log = slog.New(slog.NewTextHandler(&buf, nil))
	r5.cfg.Audit = nil
	r5.recordStepRefusal(t.Context(), "build", "refused")

	if out := buf.String(); !strings.Contains(out, "the step refusal has no audit to record it") ||
		!strings.Contains(out, "refused") {
		t.Fatalf("log with no audit = %q; want the refusal in the log", out)
	}
}

// TestRefuseStepAfterALostClaim sets the lost state of a run directly and
// calls refuseStep, with no fake server and no renewal loop, so the order of
// the events is fixed. A step whose claim is lost before its start is
// refused; the same step on a run that holds its claim is not.
func TestRefuseStepAfterALostClaim(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		lost    bool
		refused bool
		reason  string
	}{
		{name: "the claim is lost", lost: true, refused: true, reason: claimLostReason},
		{name: "the claim is held", lost: false, refused: false, reason: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var (
				cfg  Config
				step protocol.Step
			)

			step.Name, step.Role, step.Args = "hook", string(job.RoleHook), []string{"true"}

			r := &phaseRun{
				cfg: &cfg, log: slog.New(slog.DiscardHandler), sess: nil, profile: "", mu: sync.Mutex{},
				lost: false, canceled: false, events: make(chan struct{}, 1), checkout: "", home: "", tmp: "",
				steps: nil, kill: syscall.Kill,
			}

			if tt.lost {
				r.markLost()
			}

			res, refused := r.refuseStep(&step, nil)
			if refused != tt.refused || res.reason != tt.reason {
				t.Fatalf("refuseStep = %+v, %t; want refused %t with reason %q", res, refused, tt.refused, tt.reason)
			}

			if refused && res.exitCode != -1 {
				t.Fatalf("refuseStep exit code = %d, want -1 for a step that does not start", res.exitCode)
			}
		})
	}
}
