package run_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
		{"empty program", []string{"", marker}, "no program"},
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
		// The launcher waits on the real clock to keep its rate cap, so this
		// test reads the time of each chunk from the real clock too.
		f.now = time.Now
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
		wantLogOnly(t, cfg, "write the step state")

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
		wantLogOnly(t, cfg, "write the step state")
	})
}

// TestLauncherReportsNoRestartItCannotRecord stores the state of a running
// step, as after a restart of the launcher. The temporary file of a save is a
// directory, so the save of the done state fails: the launcher starts no
// process, reports no exit, fails the phase and writes one log line and no
// audit record.
func TestLauncherReportsNoRestartItCannotRecord(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := newStore(t, dir)

	running := goodState("ok")
	running.State = run.StepRunning

	if err := store.Save(running); err != nil {
		t.Fatalf("save: %v", err)
	}

	if err := os.Mkdir(filepath.Join(dir, testClaim, "ok.json.tmp"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	marker := filepath.Join(t.TempDir(), "started")
	f := newFake(step("ok", "touch", marker))
	cfg := config(t, f)
	cfg.StepState = store
	wantExit(t, cfg, launcher.ExitOK)

	wantNotStarted(t, f, marker)
	wantLogOnly(t, cfg, "write the step state")

	if len(f.begun) != 0 {
		t.Fatalf("begun = %v, want no begin after a restart", f.begun)
	}
}

// TestLauncherLeavesNoStartingStateWhenTheBeginFails makes the server refuse
// the begin of a step. No process started, so the next start must run the step
// as a new step and must not report that the launcher restarted before the
// step ended.
func TestLauncherLeavesNoStartingStateWhenTheBeginFails(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "started")

	first := newFake(step("ok", "touch", marker))
	first.beginErr = refusal(400, protocol.ErrorInvalid)
	cfg := config(t, first)
	cfg.StepState = newStore(t, dir)
	wantExit(t, cfg, launcher.ExitOK)

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the step started after a refused begin")
	}

	second := newFake(step("ok", "touch", marker))
	cfg = config(t, second)
	cfg.StepState = newStore(t, dir)
	wantExit(t, cfg, launcher.ExitOK)

	if len(second.begun) != 1 || second.begun[0] != "ok" {
		t.Fatalf("begun = %v, want the step to begin as a new step", second.begun)
	}

	if second.finish == nil || strings.Contains(second.finish.Message, "restarted before the step ended") {
		t.Fatalf("finish = %+v, want no report of a restart for a step that never began", second.finish)
	}

	if end, ok := second.ends["ok"]; !ok || end.ExitCode != 0 {
		t.Fatalf("ends = %+v, want exit 0 of the new step", second.ends)
	}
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

// wantLogOnly checks that the launcher wrote the given log line once and no
// audit record: a local state file I/O failure is log-only.
func wantLogOnly(t *testing.T, cfg runConfig, line string) {
	t.Helper()

	audit, ok := cfg.Audit.(*claimStepAudit)
	if !ok {
		t.Fatalf("audit = %T, want *claimStepAudit", cfg.Audit)
	}

	if entries := audit.recorded(); len(entries) != 0 {
		t.Fatalf("audit = %+v, want no entry for a local state file failure", entries)
	}

	if lines := strings.Count(cfg.messages.String(), line); lines != 1 {
		t.Fatalf("messages = %q, want one line %q, got %d", cfg.messages.String(), line, lines)
	}
}

// wantOneRefusal checks that the audit of cfg holds one refusal of the claim
// key job-1.plan (the job and the phase) and the step step, with a reason
// that contains want.
func wantOneRefusal(t *testing.T, cfg runConfig, step, want string) {
	t.Helper()

	audit, ok := cfg.Audit.(*claimStepAudit)
	if !ok {
		t.Fatalf("audit = %T, want *claimStepAudit", cfg.Audit)
	}

	entries := audit.recorded()
	if len(entries) != 1 || entries[0].claim != "job-1.plan" || entries[0].step != step ||
		!strings.Contains(entries[0].reason, want) {
		t.Fatalf("audit = %+v, want one entry for claim job-1.plan, step %s and %q", entries, step, want)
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

	// An unknown state is a refusal with an audit entry; a state file that
	// cannot be read is a local I/O failure, so it writes the log line
	// logLine and no audit record.
	hostile := []struct {
		name    string
		data    string
		want    string
		logLine string
	}{
		{
			"unknown state starts no process", `{"claim":"job-1.plan","name":"ok","state":"paused"}`,
			"the local step state is not valid", "",
		},
		{"unreadable state starts no process", `{`, "the local step state could not be read", "read the step state"},
	}

	for _, tc := range hostile {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkHostileState(t, tc.data, tc.want, tc.logLine)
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

		for _, tc := range []struct {
			name   string
			signal string
			want   int
		}{
			{name: "SIGTERM", signal: "TERM", want: 143},
			{name: "SIGKILL", signal: "KILL", want: 137},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				f := newFake(step("sig", "sh", "-c", "kill -"+tc.signal+" $$"))
				wantExit(t, config(t, f), launcher.ExitOK)
				if end := f.ends["sig"]; end.ExitCode != tc.want {
					t.Fatalf("end = %+v, want exit code %d", end, tc.want)
				}
			})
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

	f := newFake(step("log", "sh", "-c", "printf aaaabbbbcccc"))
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

// TestLauncherRestartKeepsLogCountAndHash takes the step state at the moment
// that the server gets chunk 3: chunks 0, 1 and 2 are acknowledged and the
// step still runs. The state must hold the chunk count and the SHA-256 of the
// three acknowledged chunks. A launcher that restarts with this state reports
// that count and that hash, not 0 and an empty hash.
func TestLauncherRestartKeepsLogCountAndHash(t *testing.T) {
	t.Parallel()

	f := newFake(step("log", "printf", "aaaabbbbccccdddd"))
	state := newStore(t, t.TempDir())

	var (
		midRun    run.StepState
		midRunErr error
	)

	f.onLog = func(seq int) {
		if seq == 3 {
			midRun, midRunErr = state.Load(testClaim, "log")
		}
	}

	cfg := config(t, f)
	cfg.StepState = state
	cfg.ChunkSize = 4
	wantExit(t, cfg, launcher.ExitOK)

	if midRunErr != nil || midRun.LogChunks != 3 || midRun.LogSHA256 != sum("aaaabbbbcccc") ||
		midRun.NextLogSeq != 3 {
		t.Fatalf("state at chunk 3 = %+v, %v; want 3 chunks, the SHA-256 of aaaabbbbcccc, next sequence 3",
			midRun, midRunErr)
	}

	midRun.State = run.StepRunning
	midRun.Reported = false

	wantRestartReport(t, midRun)
}

// wantRestartReport starts a launcher with the state st of the running step
// "log". The launcher must report 3 chunks and the SHA-256 of aaaabbbbcccc,
// keep the next sequence 3 and start no step again.
func wantRestartReport(t *testing.T, st run.StepState) {
	t.Helper()

	restarted := newStore(t, t.TempDir())
	if err := restarted.Save(st); err != nil {
		t.Fatalf("save: %v", err)
	}

	f := newFake(step("log", "printf", "aaaabbbbccccdddd"))
	cfg := config(t, f)
	cfg.StepState = restarted
	wantExit(t, cfg, launcher.ExitOK)

	end := f.ends["log"]
	if end.ExitCode != -1 || end.LogChunks != 3 || end.LogSHA256 != sum("aaaabbbbcccc") {
		t.Fatalf("end after the restart = %+v, want exit -1, 3 chunks and the SHA-256 of aaaabbbbcccc", end)
	}

	after, err := restarted.Load(testClaim, "log")
	if err != nil || after.NextLogSeq != 3 {
		t.Fatalf("state after the restart = %+v, %v; want the next sequence 3", after, err)
	}

	if len(f.begun) != 0 {
		t.Fatalf("begun = %v, want no second start", f.begun)
	}
}

// blockStateWrites makes each write of the state of the step name fail, and
// no read. The temporary file of the write is a directory from now on. A write
// that is in progress holds the file name until its rename, so the call tries
// again until the name is free.
func blockStateWrites(t *testing.T, dir, name string) {
	t.Helper()

	tmp := filepath.Join(dir, testClaim, name+".json.tmp")

	for {
		err := os.Mkdir(tmp, 0o700)
		if err == nil {
			return
		}

		if !errors.Is(err, os.ErrExist) {
			t.Errorf("block the state write: %v", err)

			return
		}

		if info, statErr := os.Lstat(tmp); statErr == nil && info.IsDir() {
			return
		}
	}
}

// TestDrainNextLogSeqReadFails makes the state file of the step unreadable
// after the server refuses chunk 0. The log stream cannot read the next log
// sequence, so it stops and sends no chunk after the refused one: a chunk with a guessed sequence could repeat
// one that the server already holds. The step does not report an exit that
// the launcher cannot store.
func TestDrainNextLogSeqReadFails(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	f := newFake(step("log", "printf", "aaaabbbb"))
	// The server refuses chunk 0 once and breaks the stream. The state file
	// is not readable before the launcher sends chunk 0 again. A file in the
	// place of the claim directory fails each read and each write from now on,
	// also a write that was in progress.
	f.logErr[0] = refusal(400, protocol.ErrorInvalid)
	f.onLogTry = func(int) {
		claimDir := filepath.Join(dir, testClaim)

		if err := os.RemoveAll(claimDir); err != nil {
			t.Errorf("remove the claim directory: %v", err)
		}

		if err := os.WriteFile(claimDir, []byte("x"), 0o600); err != nil {
			t.Errorf("block the state read: %v", err)
		}
	}

	cfg := config(t, f)
	cfg.StepState = newStore(t, dir)
	cfg.ChunkSize = 4
	wantExit(t, cfg, launcher.ExitOK)

	if !slices.Equal(f.logSeqs, []int{0}) {
		t.Fatalf("log chunks sent = %v, want only the refused attempt of the sequence 0", f.logSeqs)
	}

	if !strings.Contains(cfg.messages.String(), "read the next log sequence") {
		t.Fatalf("messages = %q, want the failed read of the next log sequence", cfg.messages.String())
	}

	if f.endCalls != 0 || f.finish == nil || f.finish.Succeeded {
		t.Fatalf("exit reports = %d, finish = %+v; want no exit report and a failed step", f.endCalls, f.finish)
	}
}

// TestDrainNextLogSeqStoreFails makes the store of the next log sequence fail
// when the server accepts chunk 0. The log stream stops, and the launcher
// never sends the sequence 0 again or a later chunk.
func TestDrainNextLogSeqStoreFails(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	f := newFake(step("log", "printf", "aaaabbbb"))
	// The server refuses chunk 0 once, so that chunks 0 and 1 wait together in
	// the queue of the broken stream. The next drain sends chunk 0 and then
	// has the chunk 1 to send.
	f.logErr[0] = refusal(400, protocol.ErrorInvalid)
	f.onLog = func(int) { blockStateWrites(t, dir, "log") }

	cfg := config(t, f)
	cfg.StepState = newStore(t, dir)
	cfg.ChunkSize = 4
	wantExit(t, cfg, launcher.ExitOK)

	if !slices.Equal(f.logSeqs, []int{0, 0}) {
		t.Fatalf("log chunks sent = %v, want the refused and the accepted sequence 0 and no other chunk; messages: %s",
			f.logSeqs, cfg.messages.String())
	}

	if !strings.Contains(cfg.messages.String(), "store the next log sequence") {
		t.Fatalf("messages = %q, want the failed store of the next log sequence", cfg.messages.String())
	}

	if f.endCalls != 0 || f.finish == nil || f.finish.Succeeded {
		t.Fatalf("exit reports = %d, finish = %+v; want no exit report and a failed step", f.endCalls, f.finish)
	}
}

// TestReportStoredSaveFails restarts the launcher with the done state of a
// step that the server does not hold. The server stores the exit, then the
// save of the reported state fails. The launcher writes one log line, fails
// the phase with the reason, and sends no log chunk.
func TestReportStoredSaveFails(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	state := newStore(t, dir)

	done := goodState("ok")
	done.ExitCode, done.NextLogSeq, done.LogChunks = 3, 1, 1

	if err := state.Save(done); err != nil {
		t.Fatalf("save: %v", err)
	}

	f := newFake(step("ok", "true"))
	f.onEnd = func() { blockStateWrites(t, dir, "ok") }

	cfg := config(t, f)
	cfg.StepState = state
	wantExit(t, cfg, launcher.ExitOK)

	if lines := strings.Count(cfg.messages.String(), "write the step state"); lines != 1 {
		t.Fatalf("messages = %q, want one line for the failed save, got %d", cfg.messages.String(), lines)
	}

	if f.finish == nil || f.finish.Succeeded ||
		!strings.Contains(f.finish.Message, "the local step state could not be stored") {
		t.Fatalf("finish = %+v, want the phase failed because the state was not stored", f.finish)
	}

	if f.endCalls != 1 || len(f.logSeqs) != 0 || len(f.begun) != 0 {
		t.Fatalf("exit reports = %d, log chunks = %v, begun = %v; want one exit report and nothing else",
			f.endCalls, f.logSeqs, f.begun)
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

// checkHostileState writes data as the state file of the step "ok", as a
// hostile process on the host could, runs the launcher, and checks that no
// process starts and that the phase fails with want. With an empty logLine
// the refusal has one audit entry with the claim and the step; otherwise the
// launcher writes logLine once and no audit record.
func checkHostileState(t *testing.T, data, want, logLine string) {
	t.Helper()

	marker := filepath.Join(t.TempDir(), "started")
	dir := t.TempDir()
	writeStateFile(t, dir, testClaim+"/ok.json", []byte(data))

	f := newFake(step("ok", "touch", marker))
	cfg := config(t, f)
	cfg.StepState = newStore(t, dir)
	wantExit(t, cfg, launcher.ExitOK)

	if _, err := os.Stat(marker); err == nil || len(f.begun) != 0 {
		t.Fatalf("begun = %v; want no process", f.begun)
	}

	if f.finish == nil || f.finish.Succeeded || !strings.Contains(f.finish.Message, want) {
		t.Fatalf("finish = %+v, want a failed phase with %q", f.finish, want)
	}

	if logLine != "" {
		wantLogOnly(t, cfg, logLine)

		return
	}

	wantOneRefusal(t, cfg, "ok", want)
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
				StartedAt:  time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
				FinishedAt: time.Date(2026, 1, 2, 3, 4, 6, 0, time.UTC),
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
