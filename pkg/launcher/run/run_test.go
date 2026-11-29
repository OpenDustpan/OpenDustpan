package run_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

type claimStepAuditEntry struct {
	claim  string
	step   string
	reason string
}

// claimStepAudit is the test double of run.StepAudit: it records its calls.
type claimStepAudit struct {
	mu      sync.Mutex
	entries []claimStepAuditEntry
}

func (a *claimStepAudit) RecordStepRefusal(_ context.Context, claim, step, reason string) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.entries = append(a.entries, claimStepAuditEntry{claim: claim, step: step, reason: reason})

	return nil
}

// recorded returns a copy of the recorded calls.
func (a *claimStepAudit) recorded() []claimStepAuditEntry {
	a.mu.Lock()
	defer a.mu.Unlock()

	return slices.Clone(a.entries)
}

func TestRunsTheStepsAndFinishes(t *testing.T) {
	t.Parallel()

	f := newFake(step("say", "echo", "hello", "world"), step("ok", "true"))
	wantExit(t, config(t, f), launcher.ExitOK)

	if strings.Join(f.begun, ",") != "say,ok" {
		t.Fatalf("begun = %v, want say,ok", f.begun)
	}

	if got := f.log("say"); got != "hello world\n" {
		t.Fatalf("log of say = %q", got)
	}

	end := f.ends["say"]
	if end.ExitCode != 0 || end.LogChunks != 1 || end.LogSHA256 != sum("hello world\n") ||
		end.FinishedAt.Before(end.StartedAt) {
		t.Fatalf("end of say = %+v", end)
	}

	if end := f.ends["ok"]; end.LogChunks != 0 || end.LogSHA256 != "" {
		t.Fatalf("end of ok = %+v, want no log", end)
	}

	if f.finish == nil || !f.finish.Succeeded {
		t.Fatalf("finish = %+v, want succeeded", f.finish)
	}
}

func TestAFailedStepFailsThePhase(t *testing.T) {
	t.Parallel()

	allowed := step("may-fail", "false")
	allowed.AllowFailure = true

	cases := []struct {
		name      string
		steps     []protocol.Step
		begun     string
		succeeded bool
		message   string
	}{
		{
			"failure stops",
			[]protocol.Step{step("fail", "false"), step("after", "true")},
			"fail", false,
			"step fail ended with the exit code 1",
		},
		{"allowed failure", []protocol.Step{allowed, step("after", "true")}, "may-fail,after", true, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(tc.steps...)
			wantExit(t, config(t, f), launcher.ExitOK)

			if strings.Join(f.begun, ",") != tc.begun {
				t.Fatalf("begun = %v, want %s", f.begun, tc.begun)
			}

			if f.finish == nil || f.finish.Succeeded != tc.succeeded || f.finish.Message != tc.message {
				t.Fatalf("finish = %+v, want %v %q", f.finish, tc.succeeded, tc.message)
			}
		})
	}
}

// TestMasksAcrossChunkBorders sends a log with the handoff token in chunks
// of 3 bytes: no chunk and no join of chunks holds the token.
func TestMasksAcrossChunkBorders(t *testing.T) {
	t.Parallel()

	f := newFake(step("leak", "echo", "token", handoff, "end"))
	cfg := config(t, f)
	cfg.ChunkSize = 3

	wantExit(t, cfg, launcher.ExitOK)

	got := f.log("leak")
	if got != "token "+launcher.MaskText+" end\n" {
		t.Fatalf("log = %q, want the token masked", got)
	}

	end := f.ends["leak"]
	if end.LogChunks != len(f.logs["leak"]) || end.LogChunks < 2 || end.LogSHA256 != sum(got) {
		t.Fatalf("end = %+v with %d chunks, want the count and the hash of the stored log", end, len(f.logs["leak"]))
	}
}

// TestTheStepEnvironment checks that a step gets only the variables of the
// launcher contract, and never the environment of the launcher.
func TestTheStepEnvironment(t *testing.T) {
	t.Parallel()

	f := newFake(selfStep(t, "names", "names"))
	wantExit(t, config(t, f), launcher.ExitOK)

	want := "DUSTPAN_JOB_ID DUSTPAN_NAMESPACE DUSTPAN_PHASE DUSTPAN_SERVER_URL DUSTPAN_STEP DUSTPAN_UNIT HOME LANG " +
		helperVar + " PATH TMPDIR\n"
	// A test binary that was built with -cover prints this line to stderr when
	// it starts as the step program and GOCOVERDIR is not set. The launcher
	// contract hides GOCOVERDIR from the step, so the line is not a variable.
	got := strings.ReplaceAll(f.log("names"), "warning: GOCOVERDIR not set, no coverage data emitted\n", "")
	if got != want {
		t.Fatalf("variables = %q, want %q", got, want)
	}
}

// TestLeftProcessesEnd checks that a process that a step leaves running
// ends with the step.
func TestLeftProcessesEnd(t *testing.T) {
	t.Parallel()

	f := newFake(selfStep(t, "spawn", "spawn"))
	wantExit(t, config(t, f), launcher.ExitOK)

	wantGone(t, childOf(t, f.log("spawn")))

	if f.finish == nil || !f.finish.Succeeded {
		t.Fatalf("finish = %+v, want succeeded", f.finish)
	}
}

func TestACancelStopsTheProcessGroup(t *testing.T) {
	t.Parallel()

	f := newFake(selfStep(t, "wait", "spawn-wait"), step("after", "true"))
	f.renew = func(n int) *session.Response {
		if n < 3 {
			return nil
		}

		return answer(200, &protocol.RenewResponse{ExpiresAt: time.Now(), Canceled: true, SessionOpen: false})
	}

	wantExit(t, config(t, f), launcher.ExitOK)
	wantGone(t, childOf(t, f.log("wait")))

	if f.finish == nil || f.finish.Succeeded || f.finish.Message != "step wait: the job was canceled" {
		t.Fatalf("finish = %+v, want failed by the cancel", f.finish)
	}

	if len(f.begun) != 1 {
		t.Fatalf("begun = %v, want only the canceled step", f.begun)
	}
}

func TestALostClaimKillsTheStep(t *testing.T) {
	t.Parallel()

	f := newFake(selfStep(t, "wait", "spawn-wait"), step("after", "true"))
	f.renew = func(n int) *session.Response {
		if n < 3 {
			return nil
		}

		return refusal(409, protocol.ErrorClaimLost)
	}

	wantExit(t, config(t, f), launcher.ExitClaimLost)
	wantGone(t, childOf(t, f.log("wait")))

	if f.finishes != 0 || len(f.ends) != 0 {
		t.Fatalf("finishes = %d, ends = %v; want no report after a lost claim", f.finishes, f.ends)
	}
}

func TestLauncherRefusesShellArgs(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "started")
	bigArg := strings.Repeat("a", 131072+1)
	tooMany := make([]string, 256+1)
	for i := range tooMany {
		tooMany[i] = "a"
	}

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"empty list", nil, "no program"},
		{"too many args", tooMany, "above 256"},
		{"too many bytes", []string{bigArg}, "more than 131072 bytes"},
		{"nul byte", []string{"touch", "a\x00b"}, "NUL byte"},
		{"relative program", []string{"./touch", marker}, "not a bare name or an absolute path"},
		{"unclean absolute program", []string{"/usr/../usr/bin/touch", marker}, "not a clean absolute path"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(step("bad", tc.args...))
			cfg := config(t, f)
			wantExit(t, cfg, launcher.ExitOK)

			if f.finish == nil || f.finish.Succeeded {
				t.Fatalf("finish = %+v, want a failed phase", f.finish)
			}

			if !strings.Contains(f.finish.Message, run.StepInvalidCode) ||
				!strings.Contains(f.finish.Message, tc.want) {
				t.Fatalf("finish = %+v, want code %q and %q", f.finish, run.StepInvalidCode, tc.want)
			}

			if _, err := os.Stat(marker); err == nil {
				t.Fatal("the program of a refused step started")
			}

			wantOneRefusal(t, cfg, "bad", tc.want)
		})
	}
}

// TestLauncherKeepsShellTextAsOneArgument checks that the launcher starts the
// program with the argument list and no shell: shell text stays one
// argument.
func TestLauncherKeepsShellTextAsOneArgument(t *testing.T) {
	t.Parallel()

	f := newFake(step("argv", "printf", "[%s]", "a; rm -rf x", "b c"))
	wantExit(t, config(t, f), launcher.ExitOK)

	if got := f.log("argv"); got != "[a; rm -rf x][b c]" {
		t.Fatalf("log = %q, want each argument whole and no shell", got)
	}
}

// TestLauncherLimitsTheLogStream checks the limits of the log stream of a
// step: at most run.MaxChunkSize bytes in a chunk and at most
// run.MaxChunksPerSecond chunks in one second.
func TestLauncherLimitsTheLogStream(t *testing.T) {
	t.Parallel()

	t.Run("chunk size cap", func(t *testing.T) {
		t.Parallel()

		f := newFake(step("big", "head", "-c", "70000", "/dev/zero"))
		wantExit(t, config(t, f), launcher.ExitOK)

		total := 0

		for i, c := range f.logs["big"] {
			if len(c) > run.MaxChunkSize {
				t.Errorf("chunk %d has %d bytes, above %d", i, len(c), run.MaxChunkSize)
			}

			total += len(c)
		}

		if total != 70000 {
			t.Fatalf("log has %d bytes, want 70000", total)
		}
	})

	t.Run("chunk rate cap", func(t *testing.T) {
		t.Parallel()

		const n = 40

		f := newFake(step("fast", "printf", "%s", strings.Repeat("x", n)))
		cfg := config(t, f)
		cfg.ChunkSize = 1
		wantExit(t, cfg, launcher.ExitOK)

		if len(f.logAt) != n {
			t.Fatalf("chunks = %d, want %d", len(f.logAt), n)
		}

		// The first chunk can wait on the call; the next ones each wait at
		// least the gap of the rate.
		minSpan := (n - 5) * time.Second / run.MaxChunksPerSecond
		if span := f.logAt[n-1].Sub(f.logAt[0]); span < minSpan {
			t.Fatalf("%d chunks took %v, want at least %v", n, span, minSpan)
		}
	})

	for name, size := range map[string]int{
		"chunk size above the cap refused": run.MaxChunkSize + 1,
		"negative chunk size refused":      -1,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFake(step("ok", "true"))
			cfg := config(t, f)
			cfg.ChunkSize = size
			wantExit(t, cfg, launcher.ExitUsage)

			if len(f.begun) != 0 {
				t.Fatalf("begun = %v, want no step", f.begun)
			}
		})
	}
}

// TestLauncherStartsNoStepItCannotRecord makes the step state fail before the
// process of the step starts: at the first save, and at the save of the
// running state after the server recorded the begin. In both cases no
// process starts and the phase fails.
func TestLauncherStartsNoStepItCannotRecord(t *testing.T) {
	t.Parallel()

	t.Run("first save fails", func(t *testing.T) {
		t.Parallel()

		// The step has no state file, but the temporary file of a save is a
		// directory, so no save can write it.
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, testClaim, "ok.json.tmp"), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}

		marker := filepath.Join(t.TempDir(), "started")
		f := newFake(step("ok", "touch", marker))
		cfg := config(t, f)
		cfg.StepState = newStore(t, dir)
		wantExit(t, cfg, launcher.ExitOK)

		wantNotStarted(t, f, marker)
		wantOneRefusal(t, cfg, "ok", "the local step state could not be stored")

		if len(f.begun) != 0 {
			t.Fatalf("begun = %v, want no begin before the state is stored", f.begun)
		}
	})

	t.Run("running save fails", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		marker := filepath.Join(t.TempDir(), "started")
		f := newFake(step("ok", "touch", marker))

		// After the begin, the directory of the claim is a regular file, so
		// the save of the running state fails.
		f.begin = func(string) *session.Response {
			claimDir := filepath.Join(dir, testClaim)
			if err := os.RemoveAll(claimDir); err != nil {
				t.Errorf("remove: %v", err)
			}

			if err := os.WriteFile(claimDir, nil, 0o600); err != nil {
				t.Errorf("write: %v", err)
			}

			return nil
		}

		cfg := config(t, f)
		cfg.StepState = newStore(t, dir)
		wantExit(t, cfg, launcher.ExitOK)

		wantNotStarted(t, f, marker)
		wantOneRefusal(t, cfg, "ok", "the local step state could not be stored")
	})
}

// wantNotStarted checks that the step "ok" did not make marker, reported no
// exit, and failed the phase because its state could not be stored.
func wantNotStarted(t *testing.T, f *fakeServer, marker string) {
	t.Helper()

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the step started with no stored state")
	}

	if f.endCalls != 0 {
		t.Fatalf("exit reports = %d, want none", f.endCalls)
	}

	if f.finish == nil || f.finish.Succeeded ||
		!strings.Contains(f.finish.Message, "the local step state could not be stored") {
		t.Fatalf("finish = %+v, want a failure because the state could not be stored", f.finish)
	}
}

// wantOneRefusal checks that the audit of cfg holds one refusal of the claim
// job-1 and the step step, with a reason that contains want.
func wantOneRefusal(t *testing.T, cfg runConfig, step, want string) {
	t.Helper()

	audit, ok := cfg.Audit.(*claimStepAudit)
	if !ok {
		t.Fatalf("audit = %T, want *claimStepAudit", cfg.Audit)
	}

	entries := audit.recorded()
	if len(entries) != 1 || entries[0].claim != "job-1" || entries[0].step != step ||
		!strings.Contains(entries[0].reason, want) {
		t.Fatalf("audit = %+v, want one entry for claim job-1, step %s and %q", entries, step, want)
	}
}

// TestRunRefusesAConfigWithNoStepStateOrAudit checks that Run fails closed
// when the caller gives no step state or no audit: no field takes a default.
func TestRunRefusesAConfigWithNoStepStateOrAudit(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		set  func(cfg runConfig)
	}{
		{"no step state", func(cfg runConfig) { cfg.StepState = nil }},
		{"no audit", func(cfg runConfig) { cfg.Audit = nil }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			marker := filepath.Join(t.TempDir(), "started")
			f := newFake(step("ok", "touch", marker))
			cfg := config(t, f)
			tc.set(cfg)
			wantExit(t, cfg, launcher.ExitUsage)

			if _, err := os.Stat(marker); err == nil || len(f.begun) != 0 {
				t.Fatalf("begun = %v, marker %v; want no step", f.begun, err)
			}
		})
	}
}

func TestLauncherReportExitAfterRestart(t *testing.T) {
	t.Parallel()

	restarts := []struct {
		name     string
		state    string
		wantExit int
		wantMsg  string
	}{
		{"restart after done reports the stored exit once", run.StepDone, 7, ""},
		{"restart while running", run.StepRunning, -1, "the launcher restarted before the step ended"},
		{"restart while starting", run.StepStarting, -1, "the launcher restarted before the step ended"},
	}

	for _, tc := range restarts {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkRestart(t, tc.state, tc.wantExit, tc.wantMsg)
		})
	}

	t.Run("state of another claim is not used", func(t *testing.T) {
		t.Parallel()

		checkOtherClaimIgnored(t)
	})

	hostile := []struct {
		name string
		data string
		want string
	}{
		{
			"unknown state starts no process", `{"claim":"job-1.plan","name":"ok","state":"paused"}`,
			"the local step state is not valid",
		},
		{"unreadable state starts no process", `{`, "the local step state could not be read"},
	}

	for _, tc := range hostile {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkHostileState(t, tc.data, tc.want)
		})
	}

	t.Run("a refused duplicate exit report fails the step and is not stored as reported", func(t *testing.T) {
		t.Parallel()

		checkDuplicateReport(t)
	})

	t.Run("wrong claim denied", func(t *testing.T) {
		t.Parallel()

		f := newFake(step("ok", "true"))
		f.endErr = refusal(409, protocol.ErrorClaimLost)
		wantExit(t, config(t, f), launcher.ExitClaimLost)
	})

	t.Run("signal kill mapped", func(t *testing.T) {
		t.Parallel()

		f := newFake(step("sig", "sh", "-c", "kill -TERM $$"))
		wantExit(t, config(t, f), launcher.ExitOK)
		if end := f.ends["sig"]; end.ExitCode != 143 {
			t.Fatalf("end = %+v, want exit code 143", end)
		}
	})

	t.Run("a log chunk that the server retries is stored once", func(t *testing.T) {
		t.Parallel()

		f := newFake(step("log", "echo", "hello"))
		f.logErr[0] = refusal(503, protocol.ErrorUnavailable)
		cfg := config(t, f)
		cfg.Retry = time.Millisecond
		wantExit(t, cfg, launcher.ExitOK)
		if got := f.log("log"); got != "hello\n" {
			t.Fatalf("log = %q", got)
		}
		if len(f.logs["log"]) != 1 {
			t.Fatalf("chunks = %v, want one", f.logs["log"])
		}
	})
}

// TestLauncherResumesTheLogFromTheNextSequence breaks the log stream in the
// middle of a step: the server refuses chunk 1 once with an error that the
// launcher does not retry. The launcher keeps the chunk, reads the next
// sequence from the step state and continues from it: the server holds the
// whole log, with no repeated and no missing chunk (the fake server refuses
// a chunk whose sequence is not the next one).
func TestLauncherResumesTheLogFromTheNextSequence(t *testing.T) {
	t.Parallel()

	f := newFake(step("log", "sh", "-c", "printf aaaa; sleep 0.3; printf bbbb; sleep 0.3; printf cccc"))
	f.logErr[1] = refusal(400, protocol.ErrorInvalid)

	state := newStore(t, t.TempDir())
	cfg := config(t, f)
	cfg.StepState = state
	cfg.ChunkSize = 4
	cfg.FlushEvery = 50 * time.Millisecond
	wantExit(t, cfg, launcher.ExitOK)

	if got := f.log("log"); got != "aaaabbbbcccc" {
		t.Fatalf("log = %q, want aaaabbbbcccc", got)
	}

	if end := f.ends["log"]; end.LogChunks != 3 {
		t.Fatalf("end = %+v, want 3 log chunks", end)
	}

	st, err := state.Load(testClaim, "log")
	if err != nil || st.NextLogSeq != 3 {
		t.Fatalf("state = %+v, %v; want the next sequence 3", st, err)
	}
}

// checkOtherClaimIgnored stores the done state of a step of another claim
// with the same step name, and checks that the step of this claim starts and
// reports its own exit.
func checkOtherClaimIgnored(t *testing.T) {
	t.Helper()

	marker := filepath.Join(t.TempDir(), "started")
	state := newStore(t, t.TempDir())

	other := goodState("ok")
	other.Claim, other.ExitCode, other.Reported = "job-0.plan", 7, true

	if err := state.Save(other); err != nil {
		t.Fatalf("save: %v", err)
	}

	f := newFake(step("ok", "touch", marker))
	cfg := config(t, f)
	cfg.StepState = state
	wantExit(t, cfg, launcher.ExitOK)

	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the step of this claim did not start: %v", err)
	}

	if end, ok := f.ends["ok"]; !ok || end.ExitCode != 0 {
		t.Fatalf("ends = %+v, want the exit code 0 of this claim", f.ends)
	}
}

// otherBoot is a boot ID that is not the boot ID of the host.
const otherBoot = "00000000-0000-0000-0000-000000000000"

// procStart is the boot ID of the host and the start time of a process.
type procStart struct {
	boot  string
	ticks string
}

// hostStart returns the boot ID of the host and the start time of the
// process pid from /proc. It skips the test on a host with no /proc.
func hostStart(t *testing.T, pid int) procStart {
	t.Helper()

	bootData, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("the host has no /proc file system")
	}

	if err != nil {
		t.Fatalf("read the boot ID: %v", err)
	}

	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatalf("read the process status: %v", err)
	}

	_, rest, _ := bytes.CutLast(stat, []byte(")"))

	return procStart{boot: strings.TrimSpace(string(bootData)), ticks: strings.Fields(string(rest))[19]}
}

// TestLauncherEndsOnlyTheOrphanOfTheStep stores the state of a running step
// whose process group still runs, as after a restart of the launcher. The
// launcher ends the group only when the stored start identity is the identity
// of the process: a process ID that the host gave to another process, a
// restart of the host, or no identity ends no process.
func TestLauncherEndsOnlyTheOrphanOfTheStep(t *testing.T) {
	t.Parallel()

	// The launcher ends a group within 5 seconds; a group that it must not
	// end still runs after 500 milliseconds.
	const endWait, stayWait = 5 * time.Second, 500 * time.Millisecond

	same := func(p procStart) string { return p.boot + "/" + p.ticks }
	another := func(p procStart) string { return p.boot + "/1" + p.ticks }
	rebooted := func(p procStart) string { return otherBoot + "/" + p.ticks }
	none := func(procStart) string { return "" }

	orphans := []struct {
		name      string
		pidStart  func(p procStart) string
		wait      time.Duration
		wantEnded bool
	}{
		{"restart ends the orphan of a running step", same, endWait, true},
		{"restart ends no group of another process", another, stayWait, false},
		{"restart ends no group after a host restart", rebooted, stayWait, false},
		{"restart ends no group with no start identity", none, stayWait, false},
	}

	for _, tc := range orphans {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if ended := checkOrphan(t, tc.pidStart, tc.wait); ended != tc.wantEnded {
				t.Fatalf("the orphan of the step ended = %t after the restart, want %t", ended, tc.wantEnded)
			}
		})
	}
}

// checkDuplicateReport has the server refuse the exit report as a conflict:
// the step fails, the server stores no exit, and the state is not stored as
// reported.
func checkDuplicateReport(t *testing.T) {
	t.Helper()

	f := newFake(step("ok", "true"))
	f.endErr = refusal(409, protocol.ErrorConflict)
	cfg := config(t, f)
	wantExit(t, cfg, launcher.ExitOK)

	if f.finishes != 1 || f.endCalls != 0 {
		t.Fatalf("finishes = %d, stored exits = %d; want 1 and 0", f.finishes, f.endCalls)
	}

	if f.finish == nil || f.finish.Succeeded ||
		!strings.Contains(f.finish.Message, "the server did not record the end of the step") {
		t.Fatalf("finish = %+v, want the step failed because the exit was not recorded", f.finish)
	}

	st, err := cfg.StepState.Load(testClaim, "ok")
	if err != nil || st.State != run.StepDone || st.Reported {
		t.Fatalf("state = %+v, %v; want done and not reported", st, err)
	}
}

// startOrphan starts a process in its own process group, as the process of a
// step that the launcher left, and returns it with the channel of its wait.
func startOrphan(t *testing.T) (*exec.Cmd, chan error) {
	t.Helper()

	orphan := exec.CommandContext(t.Context(), "sleep", "30")
	attr := new(syscall.SysProcAttr)
	attr.Setpgid = true
	orphan.SysProcAttr = attr

	if err := orphan.Start(); err != nil {
		t.Fatalf("start the orphan: %v", err)
	}

	waited := make(chan error, 1)

	go func() { waited <- orphan.Wait() }()

	return orphan, waited
}

// orphanEnded reports whether the orphan ended within wait. It ends the
// orphan when it still runs.
func orphanEnded(t *testing.T, orphan *exec.Cmd, waited chan error, wait time.Duration) bool {
	t.Helper()

	timer := time.NewTimer(wait)
	defer timer.Stop()

	select {
	case err := <-waited:
		t.Logf("the orphan ended: %v", err)

		return true
	case <-timer.C:
		if err := orphan.Process.Kill(); err != nil {
			t.Errorf("kill the orphan: %v", err)
		}

		t.Logf("the orphan ended after the kill of the test: %v", <-waited)

		return false
	}
}

// checkOrphan stores the state of a running step whose process group still
// runs, as after a restart of the launcher, with the start identity that
// pidStart makes from the real one. It checks that the launcher starts no
// step, and reports whether the group ended within wait.
func checkOrphan(t *testing.T, pidStart func(p procStart) string, wait time.Duration) bool {
	t.Helper()

	orphan, waited := startOrphan(t)
	start := hostStart(t, orphan.Process.Pid)

	state := newStore(t, t.TempDir())
	running := goodState("ok")
	running.State, running.Pid = run.StepRunning, orphan.Process.Pid
	running.PidStart = pidStart(start)

	if err := state.Save(running); err != nil {
		t.Fatalf("save: %v", err)
	}

	f := newFake(step("ok", "true"))
	cfg := config(t, f)
	cfg.StepState = state
	wantExit(t, cfg, launcher.ExitOK)

	ended := orphanEnded(t, orphan, waited, wait)

	got, err := state.Load(testClaim, "ok")
	if err != nil || got.Pid != 0 || got.PidStart != "" || got.State != run.StepDone {
		t.Fatalf("state = %+v, %v; want done with no process ID", got, err)
	}

	if len(f.begun) != 0 || f.endCalls != 1 {
		t.Fatalf("begun = %v, ends = %d; want no begin and one exit report", f.begun, f.endCalls)
	}

	return ended
}

// checkHostileState writes data as the state file of the step "ok", as a
// hostile process on the host could, runs the launcher, and checks that no
// process starts, that the phase fails with want, and that the refusal has
// an audit entry with the claim and the step.
func checkHostileState(t *testing.T, data, want string) {
	t.Helper()

	marker := filepath.Join(t.TempDir(), "started")
	dir := t.TempDir()
	writeStateFile(t, dir, testClaim+"/ok.json", []byte(data))

	audit := &claimStepAudit{mu: sync.Mutex{}, entries: nil}
	f := newFake(step("ok", "touch", marker))
	cfg := config(t, f)
	cfg.StepState = newStore(t, dir)
	cfg.Audit = audit
	wantExit(t, cfg, launcher.ExitOK)

	if _, err := os.Stat(marker); err == nil || len(f.begun) != 0 {
		t.Fatalf("begun = %v; want no process", f.begun)
	}

	if f.finish == nil || f.finish.Succeeded || !strings.Contains(f.finish.Message, want) {
		t.Fatalf("finish = %+v, want a failed phase with %q", f.finish, want)
	}

	entries := audit.recorded()
	if len(entries) != 1 || entries[0].claim != "job-1" || entries[0].step != "ok" ||
		!strings.Contains(entries[0].reason, want) {
		t.Fatalf("audit = %+v, want one entry for claim job-1 and step ok", entries)
	}
}

// checkRestart stores a step state, runs the launcher, and checks that the
// step did not start again and that the server got the stored exit once.
func checkRestart(t *testing.T, stateName string, wantCode int, wantMsg string) {
	t.Helper()

	marker := filepath.Join(t.TempDir(), "started")
	state := newStore(t, t.TempDir())

	stored := goodState("ok")
	stored.State, stored.ExitCode = stateName, 7

	if err := state.Save(stored); err != nil {
		t.Fatalf("save: %v", err)
	}

	f := newFake(step("ok", "touch", marker))
	cfg := config(t, f)
	cfg.StepState = state
	wantExit(t, cfg, launcher.ExitOK)

	if _, err := os.Stat(marker); err == nil || len(f.begun) != 0 {
		t.Fatalf("begun = %v; the step started a second time", f.begun)
	}

	if end, ok := f.ends["ok"]; !ok || end.ExitCode != wantCode || f.endCalls != 1 {
		t.Fatalf("ends = %+v (%d reports), want one exit code %d", f.ends, f.endCalls, wantCode)
	}

	if wantMsg != "" && (f.finish == nil || !strings.Contains(f.finish.Message, wantMsg)) {
		t.Fatalf("finish = %+v, want %q", f.finish, wantMsg)
	}

	wantReported(t, state)
}

// wantReported checks that the state of the step "ok" is done and reported.
func wantReported(t *testing.T, state *run.StepStore) {
	t.Helper()

	got, err := state.Load(testClaim, "ok")
	if err != nil || !got.Reported || got.State != run.StepDone {
		t.Fatalf("state = %+v, %v; want done and reported", got, err)
	}
}

func TestLauncherDeniesTokenFromOtherClaim(t *testing.T) {
	t.Parallel()

	wantClaimLost := func(t *testing.T, err error) {
		t.Helper()

		var se *session.Error
		if !errors.As(err, &se) {
			t.Fatalf("error = %v, want session.Error", err)
		}
		if se.Status != 409 || se.Body.Code != protocol.ErrorClaimLost {
			t.Fatalf("error = %+v, want status 409 code %q", se, protocol.ErrorClaimLost)
		}
	}

	t.Run("open", func(t *testing.T) {
		t.Parallel()

		f := newFake(step("ok", "true"))
		f.openAnswer = refusal(409, protocol.ErrorClaimLost)
		_, err := session.Open(
			t.Context(),
			&session.Client{Server: "https://dustpan.example.com", Transport: f, Release: "0.0.1", Now: nil},
			"handoff-token",
		)
		wantClaimLost(t, err)
		wantExit(t, config(t, f), launcher.ExitClaimLost)
	})

	t.Run("stream", func(t *testing.T) {
		t.Parallel()

		f := newFake(step("log", "echo", "hello"))
		f.logErr[0] = refusal(409, protocol.ErrorClaimLost)
		c := &session.Client{Server: "https://dustpan.example.com", Transport: f, Release: "0.0.1", Now: nil}
		sess, err := session.Open(t.Context(), c, "handoff-token")
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		err = sess.PutLog(t.Context(), "log", 0, []byte("x"))
		wantClaimLost(t, err)

		g := newFake(step("log", "echo", "hello"))
		g.logErr[0] = refusal(409, protocol.ErrorClaimLost)
		wantExit(t, config(t, g), launcher.ExitClaimLost)
	})

	t.Run("exit", func(t *testing.T) {
		t.Parallel()

		f := newFake(step("ok", "true"))
		f.endErr = refusal(409, protocol.ErrorClaimLost)
		c := &session.Client{Server: "https://dustpan.example.com", Transport: f, Release: "0.0.1", Now: nil}
		sess, err := session.Open(t.Context(), c, "handoff-token")
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		err = sess.EndStep(
			t.Context(),
			"ok",
			protocol.StepEnd{
				ExitCode:   0,
				StartedAt:  time.Now().UTC(),
				FinishedAt: time.Now().UTC(),
				LogChunks:  0,
				LogSHA256:  "",
			},
		)
		wantClaimLost(t, err)

		g := newFake(step("ok", "true"))
		g.endErr = refusal(409, protocol.ErrorClaimLost)
		wantExit(t, config(t, g), launcher.ExitClaimLost)
	})
}

func TestLauncherFailsClosedOnBadProgram(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "started")
	f := newFake(step("bad", "../touch", marker))
	var audit claimStepAudit
	cfg := config(t, f)
	cfg.Audit = &audit
	wantExit(t, cfg, launcher.ExitOK)
	if f.finish == nil || f.finish.Succeeded {
		t.Fatalf("finish = %+v, want refusal", f.finish)
	}
	if !strings.Contains(f.finish.Message, run.StepInvalidCode) {
		t.Fatalf("finish = %+v, want %q", f.finish, run.StepInvalidCode)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("refused step started")
	}
	entries := audit.recorded()
	if len(entries) == 0 {
		t.Fatal("want audit entry with claim and step")
	}
	e := entries[0]
	if e.claim == "" || e.step != "bad" {
		t.Fatalf("audit entry = %+v, want claim and step=bad", e)
	}
}

// TestLauncherFailsClosedOnAnUnknownRole sends a step whose argument list is
// in the bounds but whose role is not tool or hook. CheckStepArgs accepts it,
// so the refusal comes from the command builder. No process starts and the
// refusal has an audit entry.
func TestLauncherFailsClosedOnAnUnknownRole(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "started")
	bad := step("bad", "touch", marker)
	bad.Role = "admin"

	f := newFake(bad)
	cfg := config(t, f)
	wantExit(t, cfg, launcher.ExitOK)

	const want = "the role of the step is not tool or hook"
	if f.finish == nil || f.finish.Succeeded || !strings.Contains(f.finish.Message, want) {
		t.Fatalf("finish = %+v, want a failed phase with %q", f.finish, want)
	}

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the step of an unknown role started")
	}

	wantOneRefusal(t, cfg, "bad", want)
}

func TestTheLauncherStopsAStep(t *testing.T) {
	t.Parallel()

	timed := step("slow", "sleep", "30")
	timed.Timeout = protocol.FromStd(200 * time.Millisecond)

	cases := []struct {
		name    string
		step    protocol.Step
		stop    bool
		message string
	}{
		{"timeout", timed, false, "step slow: the step did not end in 200ms"},
		{"stop signal", step("slow", "sleep", "30"), true, "step slow: the launcher got a stop signal"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(tc.step)
			cfg := config(t, f)

			if tc.stop {
				stop := make(chan struct{})
				cfg.Stop = stop

				time.AfterFunc(200*time.Millisecond, func() { close(stop) })
			}

			started := time.Now()
			wantExit(t, cfg, launcher.ExitOK)

			if time.Since(started) > 10*time.Second {
				t.Fatalf("the step ran for %v", time.Since(started))
			}

			if f.finish == nil || f.finish.Succeeded || f.finish.Message != tc.message {
				t.Fatalf("finish = %+v, want %q", f.finish, tc.message)
			}

			if f.ends["slow"].ExitCode != -1 {
				t.Fatalf("end = %+v, want the exit code -1 of a signal", f.ends["slow"])
			}
		})
	}
}
