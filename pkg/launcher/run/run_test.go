package run_test

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// signalExitBase is the base of the exit code of a process that a signal
// ended.
const signalExitBase = 128

// TestLauncherRefusesShellArgs proves that shell text in one argument stays
// one argument: no shell runs, so the marker file never appears.
func TestLauncherRefusesShellArgs(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "started")
	f := newFake(step("echo", "echo", "x; touch "+marker))

	wantExit(t, config(t, f), launcher.ExitOK)

	if got := f.log("echo"); got != "x; touch "+marker+"\n" {
		t.Fatalf("log = %q, want the argument as it is", got)
	}

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a shell ran the semicolon text")
	}
}

// TestLauncherReportExitAfterRestart proves that a restart before the report
// of a done step starts no step twice and reports the stored exit once.
func TestLauncherReportExitAfterRestart(t *testing.T) {
	t.Parallel()

	f := newFake(step("done", "echo", "hi"))
	cfg := config(t, f)

	st := run.StepState{
		Name:          "done",
		State:         "done",
		ExitCode:      3,
		Reason:        "",
		StartedAt:     "2026-12-05T12:00:00Z",
		FinishedAt:    "2026-12-05T12:00:01Z",
		NextLogSeq:    1,
		LogChunks:     1,
		LogSHA256:     sum("hi\n"),
		LogNotStore:   false,
		Pid:           0,
		PidStart:      "",
		BootID:        "",
		Sid:           0,
		Reported:      false,
		CleanupMode:   "",
		SweepFailure:  "",
		UnstoredState: nil,
	}
	if err := cfg.StepState.Store("done", st); err != nil {
		t.Fatalf("store the done state: %v", err)
	}

	wantExit(t, cfg, launcher.ExitOK)

	if len(f.begun) != 0 {
		t.Fatalf("begun = %v, want no second start", f.begun)
	}

	got := f.ends["done"]
	if got.ExitCode != 3 || got.LogChunks != 1 || got.LogSHA256 != sum("hi\n") {
		t.Fatalf("report after the restart = %+v, want the stored exit", got)
	}

	stored, err := cfg.StepState.Load("done")
	if err != nil {
		t.Fatalf("load the stored state: %v", err)
	}

	if !stored.Reported {
		t.Fatal("the stored state is not reported after the report")
	}
}

// TestLauncherRestartKeepsLogCountAndHash proves that the state file holds
// the next log sequence, the chunk count and the running hash after each
// acknowledged chunk, and that a report after a restart gives them.
func TestLauncherRestartKeepsLogCountAndHash(t *testing.T) {
	t.Parallel()

	first := newFake(step("chunks", "printf", "abc"))
	cfg := config(t, first)
	cfg.ChunkSize = 1
	wantExit(t, cfg, launcher.ExitOK)

	st, err := cfg.StepState.Load("chunks")
	if err != nil {
		t.Fatalf("load the stored state: %v", err)
	}

	// The chunk size is 1, so each byte of the two notes is a chunk.
	note := run.CleanupModeLine("process-group") + run.NoCodeLine
	chunks := len(note) + 3

	if st.NextLogSeq != chunks || st.LogChunks != chunks || st.LogSHA256 != sum(note+"abc") {
		t.Fatalf("state = %+v, want the next sequence %d, the count %d and the hash of the log", st, chunks, chunks)
	}

	// A restart during the step reads the stored log values and reports
	// them. The running state has a process, so it carries a pid and an
	// identity that no live process matches: the orphan kill finds nothing.
	st.State = "running"
	st.Reported = false
	st.Pid = 4242
	st.PidStart = "0123abcd-0000:42"
	st.BootID = "0123abcd-0000"
	st.Sid = 4242

	if err = cfg.StepState.Store("chunks", st); err != nil {
		t.Fatalf("store the running state: %v", err)
	}

	second := newFake(step("chunks", "printf", "abc"))
	restarted := config(t, second)
	restarted.WorkDir = cfg.WorkDir
	restarted.StepState = cfg.StepState

	wantExit(t, restarted, launcher.ExitOK)

	got := second.ends["chunks"]
	if got.LogChunks != chunks || got.LogSHA256 != sum(note+"abc") {
		t.Fatalf("report after the restart = %+v, want the count %d and the hash of the stored log", got, chunks)
	}

	if chunks := len(second.logs["chunks"]); chunks != 0 {
		t.Fatalf("chunks after the restart = %d, want no chunk and no repeated sequence", chunks)
	}
}

// TestLauncherRefusesBadArgumentBounds proves that each launcher-side
// argument bound refuses the step with an audit entry and starts no process.
func TestLauncherRefusesBadArgumentBounds(t *testing.T) {
	t.Parallel()

	many := make([]string, 0, job.MaxArgs+1)
	many = append(many, "true")
	many = append(many, make([]string, job.MaxArgs)...)

	cases := []struct {
		name string
		step protocol.Step
	}{
		{"zero arguments", step("bad")},
		{"257 arguments", step("bad", many...)},
		{"a NUL byte", step("bad", "true", "a\x00b")},
		{"above the byte bound", step("bad", "true", strings.Repeat("a", job.MaxArgsBytes))},
		{"an empty program", step("bad", "")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(tc.step)
			cfg := config(t, f)

			wantExit(t, cfg, launcher.ExitOK)

			if f.finish == nil || f.finish.Succeeded {
				t.Fatalf("finish = %+v, want a refused step", f.finish)
			}

			refusals := cfg.audit.calls
			if len(refusals) != 1 {
				t.Fatalf("audit calls = %+v, want one refusal", refusals)
			}

			if refusals[0].claim != "job-1/plan" || refusals[0].step != "bad" || refusals[0].reason == "" {
				t.Fatalf("audit refusal = %+v, want the claim, the step and the reason", refusals[0])
			}

			if end := f.ends["bad"]; end.ExitCode != -1 {
				t.Fatalf("end = %+v, want the exit code -1 of a refused step", end)
			}
		})
	}
}

// TestLauncherResumesTheStreamAtTheNextSeq proves that a broken chunk is
// sent again at the same sequence and the next chunk continues, with no
// repeated sequence at the server.
func TestLauncherResumesTheStreamAtTheNextSeq(t *testing.T) {
	t.Parallel()

	f := newFake(step("resume", "printf", "abc"))
	cfg := config(t, f)
	cfg.ChunkSize = 1

	broken := false
	f.logAnswer = func(_ string, seq int) *session.Response {
		if seq == 1 && !broken {
			broken = true

			return refusal(503, protocol.ErrorUnavailable)
		}

		return nil
	}

	wantExit(t, cfg, launcher.ExitOK)

	tr := cfg.StepState
	st, err := tr.Load("resume")
	if err != nil {
		t.Fatalf("load the stored state: %v", err)
	}

	note := run.CleanupModeLine("process-group") + run.NoCodeLine
	want := len(note) + 3

	if st.NextLogSeq != want || st.LogChunks != want || st.LogSHA256 != sum(note+"abc") {
		t.Fatalf("state = %+v, want the next sequence %d and the hash of the log", st, want)
	}

	stored := f.logs["resume"]
	if len(stored) != want {
		t.Fatalf("chunks = %d, want %d with no repeat", len(stored), want)
	}

	for i, chunk := range stored {
		if len(chunk) != 1 {
			t.Fatalf("chunk %d = %q, want one byte", i, chunk)
		}
	}
}

// TestRunRefusesAConfigWithNoStepStateOrAudit proves that Run refuses a
// config that has no durable state or no audit before it opens a session.
func TestRunRefusesAConfigWithNoStepStateOrAudit(t *testing.T) {
	t.Parallel()

	if code := run.Run(t.Context(), nil); code != launcher.ExitSandbox {
		t.Fatalf("Run(nil) = %d, want ExitSandbox", code)
	}

	tests := []struct {
		name   string
		change func(cfg *run.Config)
	}{
		{"no step state", func(cfg *run.Config) { cfg.StepState = nil }},
		{"no audit", func(cfg *run.Config) { cfg.Audit = nil }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(step("ok", "true"))
			cfg := config(t, f)
			tt.change(cfg.Config)

			wantExit(t, cfg, launcher.ExitSandbox)

			if len(f.begun) != 0 {
				t.Fatalf("begun = %v, want no step", f.begun)
			}
		})
	}
}

// TestStartRefusesNoPeerCred proves that a kernel that gives no peer
// credentials stops the launcher with ExitSandbox before a step, with the text
// of launcher.ErrPeerCred.
func TestStartRefusesNoPeerCred(t *testing.T) {
	t.Parallel()

	f := newFake(step("ok", "true"))
	cfg := config(t, f)
	run.SetPeerCheck(cfg.Config, func(*net.UnixConn) (uint32, error) {
		return 0, fmt.Errorf("%w: no SO_PEERCRED in the test", launcher.ErrPeerCred)
	})

	wantExit(t, cfg, launcher.ExitSandbox)

	if len(f.begun) != 0 {
		t.Fatalf("begun = %v, want no step", f.begun)
	}

	if text := cfg.messages.String(); !strings.Contains(text, launcher.ErrPeerCred.Error()) {
		t.Fatalf("messages = %q, want the text of ErrPeerCred", text)
	}
}

// TestStartRefusesAnotherPeerUser proves that a peer check that reads another
// user than the launcher stops the launcher with ExitSandbox: the self-test
// does not trust a value that it cannot prove.
func TestStartRefusesAnotherPeerUser(t *testing.T) {
	t.Parallel()

	// A user ID that is not the user of the test process.
	other := uint32(4000)
	if os.Geteuid() == 4000 {
		other = 4001
	}

	f := newFake(step("ok", "true"))
	cfg := config(t, f)
	run.SetPeerCheck(cfg.Config, func(*net.UnixConn) (uint32, error) {
		return other, nil
	})

	wantExit(t, cfg, launcher.ExitSandbox)

	if len(f.begun) != 0 {
		t.Fatalf("begun = %v, want no step", f.begun)
	}
}

// TestStartRefusesColonInSecretsDir proves that a memory volume directory
// with ":" stops the launcher with ExitUsage before a step: ":" separates the
// paths of KUBECONFIG.
func TestStartRefusesColonInSecretsDir(t *testing.T) {
	t.Parallel()

	f := newFake(step("ok", "true"))
	cfg := config(t, f)
	cfg.SecretsDir = filepath.Join(t.TempDir(), "a:b")

	if err := os.Mkdir(cfg.SecretsDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	wantExit(t, cfg, launcher.ExitUsage)

	if len(f.begun) != 0 {
		t.Fatalf("begun = %v, want no step", f.begun)
	}

	// The text handler escapes the quotes of the message.
	if text := cfg.messages.String(); !strings.Contains(text, `--secrets-dir must not hold \":\".`) {
		t.Fatalf("messages = %q, want the refusal of the flag", text)
	}
}

// TestRunRefusesABadWorkDir proves that a work directory that is the root,
// is missing, or is not a directory stops the launcher before a step, with
// a message that names the directory and --work-dir.
func TestRunRefusesABadWorkDir(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write the file: %v", err)
	}

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("read the working directory: %v", err)
	}

	relative, err := filepath.Rel(cwd, t.TempDir())
	if err != nil {
		t.Fatalf("make the relative path: %v", err)
	}

	tests := []struct {
		name    string
		workDir string
	}{
		{"the root", "/"},
		{"a relative directory", relative},
		{"a missing directory", filepath.Join(t.TempDir(), "missing")},
		{"a file", file},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(step("ok", "true"))
			cfg := config(t, f)
			cfg.WorkDir = tt.workDir

			wantExit(t, cfg, launcher.ExitSandbox)

			if len(f.begun) != 0 {
				t.Fatalf("begun = %v, want no step", f.begun)
			}

			// The guard of prepareDirs alone writes this text; a later
			// failure of the file system does not name the value and the
			// flag in one message.
			text := cfg.messages.String()
			if !strings.Contains(text, tt.workDir) || !strings.Contains(text, "--work-dir") {
				t.Fatalf("messages = %q, want the value %q and --work-dir", text, tt.workDir)
			}
		})
	}
}

// TestLauncherRefusesAHostileClaimAtOpen proves that a session whose claim
// the check at open refuses stops the launcher and writes an audit record.
func TestLauncherRefusesAHostileClaimAtOpen(t *testing.T) {
	t.Parallel()

	f := newFake(step("ok", "true"))
	f.assignment.Job = "../../escape"
	cfg := config(t, f)

	wantExit(t, cfg, launcher.ExitClaimLost)

	if len(f.begun) != 0 {
		t.Fatalf("begun = %v, want no step", f.begun)
	}

	refusals := cfg.audit.calls
	if len(refusals) != 1 || refusals[0].reason != "the claim is lost" || refusals[0].claim == "" {
		t.Fatalf("audit calls = %+v, want one refusal of the claim", refusals)
	}
}

// TestLauncherDeniesTokenFromOtherClaim proves that a token from another
// claim gets claim-lost with status 409 at open, at stream and at exit.
func TestLauncherDeniesTokenFromOtherClaim(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		change func(f *fakeServer)
		code   launcher.ExitCode
	}{
		{
			"open",
			func(f *fakeServer) { f.openAnswer = refusal(409, protocol.ErrorClaimLost) },
			launcher.ExitClaimLost,
		},
		{
			"stream",
			func(f *fakeServer) {
				f.logAnswer = func(string, int) *session.Response { return refusal(409, protocol.ErrorClaimLost) }
			},
			launcher.ExitClaimLost,
		},
		{
			"exit",
			func(f *fakeServer) { f.endAnswer = refusal(409, protocol.ErrorClaimLost) },
			launcher.ExitClaimLost,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(step("one", "echo", "hi"))
			tc.change(f)

			wantExit(t, config(t, f), tc.code)
		})
	}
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
	// The log starts with the notes on the cleanup mode and on the missing code.
	if end.ExitCode != 0 || end.LogChunks != len(f.logs["say"]) ||
		end.LogSHA256 != sum(run.CleanupModeLine("process-group")+run.NoCodeLine+"hello world\n") ||
		end.FinishedAt.Before(end.StartedAt) {
		t.Fatalf("end of say = %+v", end)
	}

	if end := f.ends["ok"]; end.LogChunks != 1 || end.LogSHA256 != sum(run.CleanupModeLine("process-group")) {
		t.Fatalf("end of ok = %+v, want the log of the cleanup mode note only", end)
	}

	if f.finish == nil || !f.finish.Succeeded {
		t.Fatalf("finish = %+v, want succeeded", f.finish)
	}
}

// errFailedRead is the error of a failed read of the capability sets.
var errFailedRead = errors.New("the capability read failed in the test")

// TestARunWithNoStepUserRefusesACapability gives a launcher with no step user
// each set that the rule refuses, as if the drop had left it. The run ends with
// launcher.ExitSandbox before the session exchange, and no step starts.
//
// Removal test: skip the capability rule for a launcher with no step user, and
// each row runs its step.
func TestARunWithNoStepUserRefusesACapability(t *testing.T) {
	t.Parallel()

	// Capability 0 is CAP_CHOWN.
	const chown = 1

	cases := []struct {
		name string
		sets runner.CapabilitySets
		err  error
	}{
		{"permitted", runner.CapabilitySets{Permitted: chown, Effective: 0, Ambient: 0, NoNewPrivs: true}, nil},
		{"effective", runner.CapabilitySets{Permitted: 0, Effective: chown, Ambient: 0, NoNewPrivs: true}, nil},
		{"ambient", runner.CapabilitySets{Permitted: 0, Effective: 0, Ambient: chown, NoNewPrivs: true}, nil},
		{"no_new_privs", runner.CapabilitySets{Permitted: 0, Effective: 0, Ambient: 0, NoNewPrivs: false}, nil},
		{
			"failed read",
			runner.CapabilitySets{Permitted: 0, Effective: 0, Ambient: 0, NoNewPrivs: true},
			errFailedRead,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(step("ok", "true"))
			rc := config(t, f)
			rc.Capabilities = func() (runner.CapabilitySets, error) { return tc.sets, tc.err }

			wantExit(t, rc, launcher.ExitSandbox)

			if len(f.begun) != 0 || f.finish != nil {
				t.Fatalf("begun = %v, finish = %+v, want no step and no finish", f.begun, f.finish)
			}
		})
	}
}

// TestARunOnAnOldGVisorNamesTheMissingLine gives the run the status text that an
// old gVisor writes, as its source shows it. The run ends with
// launcher.ExitSandbox and starts no step. Its message names the missing line and
// gVisor.
//
// Removal test: return no error for a line that is not there, and the message is
// another one: no_new_privs is not set.
func TestARunOnAnOldGVisorNamesTheMissingLine(t *testing.T) {
	t.Parallel()

	const (
		status = "CapInh:\t0000000000000000\nCapPrm:\t0000000000000000\nCapEff:\t0000000000000000\n" +
			"CapBnd:\t0000000000000000\nSeccomp:\t0\n"
		want = "the line CapAmb is missing. In a gVisor sandbox, the gVisor version may be too old"
	)

	f := newFake(step("ok", "true"))
	rc := config(t, f)
	rc.Capabilities = func() (runner.CapabilitySets, error) { return runner.ReadCapabilitySets(status) }

	wantExit(t, rc, launcher.ExitSandbox)

	if len(f.begun) != 0 || f.finish != nil {
		t.Fatalf("begun = %v, finish = %+v, want no step and no finish", f.begun, f.finish)
	}

	if messages := rc.messages.String(); !strings.Contains(messages, want) {
		t.Fatalf("messages = %s, want %q", messages, want)
	}
}

// TestARunWithNoStepUserRefusesASecondRead gives a launcher with no step user
// empty sets at the start check, and a capability or an error at the read after
// it. The run ends with launcher.ExitSandbox, and no step starts.
//
// Removal test: skip the second read for a launcher with no step user, and each
// row runs its step.
func TestARunWithNoStepUserRefusesASecondRead(t *testing.T) {
	t.Parallel()

	empty := runner.CapabilitySets{Permitted: 0, Effective: 0, Ambient: 0, NoNewPrivs: true}
	// Capability 0 is CAP_CHOWN.
	left := runner.CapabilitySets{Permitted: 1, Effective: 0, Ambient: 0, NoNewPrivs: true}

	for _, tc := range []struct {
		name string
		sets runner.CapabilitySets
		err  error
	}{
		{"a capability", left, nil},
		{"a failed read", empty, errFailedRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(step("ok", "true"))
			rc := config(t, f)
			reads := 0
			rc.Capabilities = func() (runner.CapabilitySets, error) {
				reads++
				if reads == 1 {
					return empty, nil
				}

				return tc.sets, tc.err
			}

			wantExit(t, rc, launcher.ExitSandbox)

			if len(f.begun) != 0 || reads != 2 {
				t.Fatalf("begun = %v after %d reads, want no step after 2 reads", f.begun, reads)
			}
		})
	}
}

// TestARunWithNoStepUserSendsNoRunAs checks that the end of a step has no runAs
// when the launcher has no step user.
func TestARunWithNoStepUserSendsNoRunAs(t *testing.T) {
	t.Parallel()

	f := newFake(step("ok", "true"))

	wantExit(t, config(t, f), launcher.ExitOK)

	if end := f.ends["ok"]; len(end.RunAs) != 0 {
		t.Fatalf("end of ok = %+v, want no runAs for a launcher with no step user", end)
	}
}

// TestARunNeedsACapabilityReader checks that a launcher with no step user and no
// reader of its capabilities is refused: the rule must run.
func TestARunNeedsACapabilityReader(t *testing.T) {
	t.Parallel()

	f := newFake(step("ok", "true"))
	rc := config(t, f)
	rc.Capabilities = nil

	if code := run.Run(t.Context(), rc.Config); code == launcher.ExitOK || len(f.begun) != 0 {
		t.Fatalf("exit %d, begun %v, want a refusal and no step", code, f.begun)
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
	if end.LogChunks != len(f.logs["leak"]) || end.LogChunks < 2 ||
		end.LogSHA256 != sum(run.CleanupModeLine("process-group")+run.NoCodeLine+got) {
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
		helperVar + " PATH TF_FORCE_LOCAL_BACKEND TMPDIR\n"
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
	f.renew = func(int) *session.Response {
		// Cancel only after the child printed its process ID, so that the
		// test never depends on the order of the two timers. The fake holds
		// its lock in the call of this hook.
		if !strings.Contains(string(bytes.Join(f.logs["wait"], nil)), "child=") {
			return nil
		}

		return answer(
			200,
			&protocol.RenewResponse{
				ExpiresAt:   time.Now(),
				Lease:       protocol.FromStd(time.Minute),
				Canceled:    true,
				SessionOpen: false,
			},
		)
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
	f.renew = func(int) *session.Response {
		// Lose the claim only after the child printed its process ID, so
		// that the test never depends on the order of the two timers. The
		// fake holds its lock in the call of this hook.
		if !strings.Contains(string(bytes.Join(f.logs["wait"], nil)), "child=") {
			return nil
		}

		return refusal(409, protocol.ErrorClaimLost)
	}

	// The clock stands still, so the lease never ends: only the answer of the
	// server can end the step before its timeout.
	f.assignment.Steps[0].Timeout = protocol.FromStd(20 * time.Second)
	cfg := config(t, f)
	cfg.Clock = func() (time.Duration, error) { return 0, nil }

	wantExit(t, cfg, launcher.ExitClaimLost)
	wantGone(t, childOf(t, f.log("wait")))

	if f.finishes != 0 || len(f.ends) != 0 {
		t.Fatalf("finishes = %d, ends = %v; want no report after a lost claim", f.finishes, f.ends)
	}
}

// TestLauncherFailsClosedOnBadProgram proves that a bad program starts no
// process and leaves an audit entry with the claim and the step.
func TestLauncherFailsClosedOnBadProgram(t *testing.T) {
	t.Parallel()

	f := newFake(step("bad", "./relative-program"))
	cfg := config(t, f)

	wantExit(t, cfg, launcher.ExitOK)

	if f.finish == nil || f.finish.Succeeded {
		t.Fatalf("finish = %+v, want a failed phase", f.finish)
	}

	refusals := cfg.audit.calls
	if len(refusals) != 1 {
		t.Fatalf("audit calls = %+v, want one refusal", refusals)
	}

	if refusals[0].claim != "job-1/plan" || refusals[0].step != "bad" || refusals[0].reason == "" {
		t.Fatalf("audit refusal = %+v, want the claim, the step and the reason", refusals[0])
	}

	if len(f.begun) != 1 || f.begun[0] != "bad" {
		t.Fatalf("begun = %v, want the refused step", f.begun)
	}
}

// TestStepSignalExitCodes proves that a step that ends on a signal reports
// the exit code 128 plus the signal number.
func TestStepSignalExitCodes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		mode string
		want int
	}{
		{"sigterm", signalExitBase + int(syscall.SIGTERM)},
		{"sigkill", signalExitBase + int(syscall.SIGKILL)},
	}

	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			t.Parallel()

			f := newFake(selfStep(t, "signal", tt.mode))
			wantExit(t, config(t, f), launcher.ExitOK)

			if end := f.ends["signal"]; end.ExitCode != tt.want {
				t.Fatalf("end = %+v, want the exit code %d", end, tt.want)
			}
		})
	}
}

// TestStepEndsWithLogNotStored proves that a step whose log the server did
// not store ends with the log error, and reports the log it did store.
func TestStepEndsWithLogNotStored(t *testing.T) {
	t.Parallel()

	f := newFake(step("leak", "echo", "hello"))
	f.logAnswer = func(string, int) *session.Response {
		return refusal(400, protocol.ErrorInvalid)
	}

	wantExit(t, config(t, f), launcher.ExitOK)

	if f.finish == nil || f.finish.Succeeded ||
		!strings.Contains(f.finish.Message, "the log of the step could not be stored") {
		t.Fatalf("finish = %+v, want the log error", f.finish)
	}

	if end := f.ends["leak"]; end.LogChunks != 0 || end.LogSHA256 != "" {
		t.Fatalf("end = %+v, want the log that the server stored", end)
	}
}

// wantReady fails the test when the read of the ready FIFO failed. A nil
// channel means the step does not use one.
func wantReady(t *testing.T, ready <-chan error) {
	t.Helper()

	if ready == nil {
		return
	}

	if err := <-ready; err != nil {
		t.Fatalf("ready FIFO: %v", err)
	}
}

// readyStep returns a step that writes to a FIFO when its process runs, and
// the stop channel that closes at that write. The open of the FIFO blocks
// until the step writes, so no timer decides when the stop comes. A stop
// that comes before the process starts ends the step with the exit code -1.
func readyStep(t *testing.T) (protocol.Step, chan struct{}, <-chan error) {
	t.Helper()

	dir := t.TempDir()
	path := filepath.Join(dir, "ready")

	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Errorf("close root: %v", err)
		}
	})

	stop, done := make(chan struct{}), make(chan error, 1)

	go func() {
		// On an error, the stop still closes and the test fails on the
		// exit code of the step.
		defer close(stop)

		fifo, err := root.Open("ready")
		if err != nil {
			done <- err

			return
		}

		_, err = fifo.Read(make([]byte, 1))
		if cerr := fifo.Close(); err == nil {
			err = cerr
		}

		done <- err
	}()

	return step("slow", "sh", "-c", `echo up > "$1"; exec sleep 30`, "sh", path), stop, done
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

			st := tc.step

			var (
				stop  chan struct{}
				ready <-chan error
			)

			if tc.stop {
				st, stop, ready = readyStep(t)
			}

			f := newFake(st)
			cfg := config(t, f)

			if tc.stop {
				cfg.Stop = stop
			}

			started := time.Now()
			wantExit(t, cfg, launcher.ExitOK)
			wantReady(t, ready)

			wantStopped(t, f, tc.message, time.Since(started))
		})
	}
}

// TestThePhaseLimitStopsTheStep checks that the time limit of the phase stops the running
// step with SIGINT, also when the step has a longer timeout, and that no other step starts.
func TestThePhaseLimitStopsTheStep(t *testing.T) {
	t.Parallel()

	slow := step("slow", "sleep", "30")
	slow.Timeout = protocol.FromStd(time.Minute)
	slow.AllowFailure = true

	// Start the command under test first. A preceding command can use up
	// the phase during setup, which tests refusal before exec instead of
	// interrupting a running process. TestNoStepStartsAfterThePhaseLimit
	// covers that case.
	f := newFake(slow, step("last", "true"))
	f.assignment.TimeLimit = protocol.FromStd(3 * time.Second)

	started := time.Now()
	wantExit(t, config(t, f), launcher.ExitOK)
	wantStopped(t, f, "step slow: the phase did not end in its time limit of 3s", time.Since(started))

	if slices.Contains(f.begun, "last") {
		t.Fatalf("begun = %v, want no step after the limit", f.begun)
	}
}

// TestNoStepStartsAfterThePhaseLimit checks that a step whose turn comes after the limit
// does not start its command. The first step ends in time, and the server is slow to take
// its log. The launcher would refuse the second step for the kind of its output too: the
// limit comes first, before the launcher reads more of the step.
func TestNoStepStartsAfterThePhaseLimit(t *testing.T) {
	t.Parallel()

	late := step("late", "true")
	late.Outputs = []protocol.Output{{Kind: "unknown", Path: "plan", Args: nil, StandardOutput: false, Needed: true}}

	f := newFake(step("first", "printf", "x"), late)
	f.assignment.TimeLimit = protocol.FromStd(time.Second)
	f.logAnswer = func(name string, _ int) *session.Response {
		if name == "first" {
			<-time.After(1100 * time.Millisecond)
		}

		return nil
	}

	wantExit(t, config(t, f), launcher.ExitOK)

	if f.finish == nil || f.finish.Succeeded ||
		f.finish.Message != "step late: the phase did not end in its time limit of 1s" {
		t.Fatalf("finish = %+v, want the time limit of the phase", f.finish)
	}

	if end := f.ends["late"]; end.ExitCode != -1 {
		t.Fatalf("end = %+v, want the exit code of a step that did not start", end)
	}
}

// TestASlowBeginStartsNoStepAfterTheLimit makes the server slow to record the begin of a
// step. The limit ends in that call, so the command of the step does not start.
func TestASlowBeginStartsNoStepAfterTheLimit(t *testing.T) {
	t.Parallel()

	mark := filepath.Join(t.TempDir(), "ran")

	f := newFake(step("late", "touch", mark))
	f.assignment.TimeLimit = protocol.FromStd(time.Second)
	f.begin = func(string) *session.Response {
		<-time.After(1100 * time.Millisecond)

		return nil
	}

	wantExit(t, config(t, f), launcher.ExitOK)

	if f.finish == nil || f.finish.Message != "step late: the phase did not end in its time limit of 1s" ||
		f.ends["late"].ExitCode != -1 {
		t.Fatalf("finish = %+v, end = %+v, want the time limit of the phase", f.finish, f.ends["late"])
	}

	if _, err := os.Stat(mark); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the command of the step ran: %v", err)
	}
}

// TestSlowCredentialsStartNoStepAfterTheLimit makes the server slow to give the credentials
// of a tool step. That call is the last one before the process starts.
func TestSlowCredentialsStartNoStepAfterTheLimit(t *testing.T) {
	t.Parallel()

	mark := filepath.Join(t.TempDir(), "ran")

	f := newFake(toolStep("touch " + mark))
	f.assignment.TimeLimit = protocol.FromStd(time.Second)
	f.credentials = func(string) *session.Response {
		<-time.After(1100 * time.Millisecond)

		return answer(200, &protocol.CredentialsResponse{
			Token:     stubBearer(),
			ExpiresAt: credentialExpiry(),
			Git:       nil,
			Files:     nil,
			Variables: nil,
			Values:    nil,
			Secrets:   nil,
			Profiles:  nil,
			Withheld:  nil,
		})
	}

	wantExit(t, config(t, f), launcher.ExitOK)

	if f.finish == nil || f.finish.Message != "step tool: the phase did not end in its time limit of 1s" ||
		f.ends["tool"].ExitCode != -1 {
		t.Fatalf("finish = %+v, end = %+v, want the time limit of the phase", f.finish, f.ends["tool"])
	}

	if _, err := os.Stat(mark); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the command of the step ran: %v", err)
	}
}

// TestACancelGoesBeforeTheLimitAsTheReason ends a phase with a cancel or a stop signal while a call
// to the server is slow, and the limit ends in the same call. The step does not start, and
// the reason is the cancel or the stop signal, not the limit.
func TestACancelGoesBeforeTheLimitAsTheReason(t *testing.T) {
	t.Parallel()

	ends := map[string]func(f *fakeServer, cfg *runConfig) func(){
		"the job was canceled": cancelOnCall, "the launcher got a stop signal": stopOnCall,
	}

	for call, install := range slowCalls() {
		for reason, end := range ends {
			t.Run(call+", "+reason, func(t *testing.T) {
				t.Parallel()

				synctest.Test(t, func(t *testing.T) {
					mark := filepath.Join(t.TempDir(), "ran")
					f := newFake(step("first", "printf", "x"), toolStep("touch "+mark))
					f.assignment.TimeLimit = protocol.FromStd(time.Second)

					cfg := config(t, f)
					// Keep the one-byte log for the final flush after printf exits.
					cfg.FlushEvery = f.assignment.TimeLimit.Std()
					install(f, end(f, &cfg))
					wantExit(t, cfg, launcher.ExitOK)

					checkCanceledTool(t, f, mark, reason)
				})
			})
		}
	}
}

// checkCanceledTool verifies that the first step finished and only the tool was refused.
func checkCanceledTool(t *testing.T, f *fakeServer, mark, reason string) {
	t.Helper()

	if first, ok := f.ends["first"]; !ok || first.ExitCode != 0 {
		t.Errorf("first step = %+v, recorded = %t, want a successful exit", first, ok)
	}

	if f.finish == nil || f.finish.Succeeded || f.finish.Message != "step tool: "+reason {
		t.Errorf("finish = %+v, want %q", f.finish, reason)
	}

	if _, err := os.Stat(mark); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the command of the step ran: %v", err)
	}
}

// slowCalls holds each response for one phase limit on the synctest clock.
// The clock can reach that deadline only after the renewal loop has processed
// the earlier cancel. Log and credentials release the fake lock for renewals.
func slowCalls() map[string]func(f *fakeServer, end func()) {
	slow := func(f *fakeServer, end func()) func() {
		return sync.OnceFunc(func() {
			end()
			<-time.After(f.assignment.TimeLimit.Std())
		})
	}
	unlocked := func(f *fakeServer, call func()) {
		f.mu.Unlock()
		defer f.mu.Lock()

		call()
	}

	return map[string]func(f *fakeServer, end func()){
		"log": func(f *fakeServer, end func()) {
			call := slow(f, end)
			f.logAnswer = func(name string, _ int) *session.Response {
				if name == "first" {
					unlocked(f, call)
				}

				return nil
			}
		},
		"begin": func(f *fakeServer, end func()) {
			call := slow(f, end)
			f.begin = func(name string) *session.Response {
				if name == "tool" {
					call()
				}

				return nil
			}
		},
		"credentials": func(f *fakeServer, end func()) {
			call := slow(f, end)
			f.credentials = func(string) *session.Response {
				unlocked(f, call)

				return answer(200, &protocol.CredentialsResponse{
					Token: stubBearer(), ExpiresAt: credentialExpiry(), Git: nil, Files: nil,
					Variables: nil, Values: nil, Secrets: nil, Profiles: nil, Withheld: nil,
				})
			}
		},
	}
}

// cancelOnCall returns a function that cancels the job: the next renewal says so.
func cancelOnCall(f *fakeServer, _ *runConfig) func() {
	var canceled atomic.Bool

	f.renew = func(int) *session.Response {
		if !canceled.Load() {
			return nil
		}

		return answer(200, &protocol.RenewResponse{
			ExpiresAt: time.Now(), Lease: protocol.FromStd(time.Minute), Canceled: true, SessionOpen: false,
		})
	}

	return func() { canceled.Store(true) }
}

// stopOnCall returns a function that sends the stop signal to the launcher.
func stopOnCall(_ *fakeServer, cfg *runConfig) func() {
	stop := make(chan struct{})
	cfg.Stop = stop

	return func() { close(stop) }
}

// TestAStepTimeoutBelowTheLimitStopsTheStep gives a step a shorter timeout than its phase.
func TestAStepTimeoutBelowTheLimitStopsTheStep(t *testing.T) {
	t.Parallel()

	slow := step("slow", "sleep", "30")
	slow.Timeout = protocol.FromStd(200 * time.Millisecond)

	f := newFake(slow)
	f.assignment.TimeLimit = protocol.FromStd(time.Minute)

	started := time.Now()
	wantExit(t, config(t, f), launcher.ExitOK)
	wantStopped(t, f, "step slow: the step did not end in 200ms", time.Since(started))
}

// wantStopped checks that the launcher stopped the step with SIGINT, with the
// message, and in less than 10 seconds.
func wantStopped(t *testing.T, f *fakeServer, message string, ran time.Duration) {
	t.Helper()

	if ran > 10*time.Second {
		t.Fatalf("the step ran for %v", ran)
	}

	if f.finish == nil || f.finish.Succeeded || f.finish.Message != message {
		t.Fatalf("finish = %+v, want %q", f.finish, message)
	}

	if f.ends["slow"].ExitCode != signalExitBase+int(syscall.SIGINT) {
		t.Fatalf("end = %+v, want the exit code of SIGINT", f.ends["slow"])
	}
}

// TestRunWritesTheCleanupMode checks that the launcher writes its cleanup
// mode to its own log and to the log of each step, and that the step end
// carries it.
func TestRunWritesTheCleanupMode(t *testing.T) {
	t.Parallel()

	f := newFake(step("say", "printf", "x"))
	cfg := config(t, f)
	wantExit(t, cfg, launcher.ExitOK)

	if !strings.Contains(cfg.messages.String(), "cleanup mode") ||
		!strings.Contains(cfg.messages.String(), "process-group") {
		t.Fatalf("launcher log = %q, want the cleanup mode", cfg.messages.String())
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if got := string(bytes.Join(f.logs["say"], nil)); !strings.HasPrefix(got, run.CleanupModeLine("process-group")) {
		t.Fatalf("step log = %q, want it to start with the cleanup mode note", got)
	}

	if end := f.ends["say"]; end.CleanupMode != "process-group" || end.SweepFailure != "" {
		t.Fatalf("end = %+v, want the mode process-group and no failure", end)
	}
}

// toolStep returns the step "tool" of the role tool that runs the shell script.
func toolStep(script string) protocol.Step {
	s := step("tool", "sh", "-c", script)
	s.Role = string(job.RoleTool)

	return s
}

// TestToolStepGetsTheOpenTofuConfiguration proves the files of a tool step: the
// variable names the configuration in the directory of the step, only its user
// reads it, the helper link starts the launcher, and the configuration is gone
// for the next step. A hook step gets no variable.
func TestToolStepGetsTheOpenTofuConfiguration(t *testing.T) {
	t.Parallel()

	first := toolStep(`grep -q '^credentials_helper "dustpan" {}$' "$TF_CLI_CONFIG_FILE" &&
test "$(stat -c %a "$TF_CLI_CONFIG_FILE")" = 600 &&
test -x "$HOME/.terraform.d/plugins/terraform-credentials-dustpan" &&
echo "$TF_CLI_CONFIG_FILE" > "$HOME/path" && echo config-found`)
	second := step("hook", "sh", "-c",
		`test -s "$HOME/path" && test ! -e "$(cat "$HOME/path")" && echo "gone:${TF_CLI_CONFIG_FILE:-unset}"`)
	f := newFake(first, second)
	rc := config(t, f)

	if code := run.Run(t.Context(), rc.Config); code != launcher.ExitOK {
		t.Fatalf("Run() = %d, want ExitOK", code)
	}

	if got := f.log("tool"); !strings.Contains(got, "config-found") {
		t.Errorf("log of the tool step = %q, want the configuration", got)
	}

	if got := f.log("hook"); !strings.Contains(got, "gone:unset") {
		t.Errorf("log of the hook step = %q, want no configuration", got)
	}
}

// TestToolStepGetsThePulumiHome proves the files of a tool step of a Pulumi
// job: a Pulumi home with the credentials file and the shared plugin directory,
// and the variables of the CLI. The token is masked in the log, and the home is
// gone after the step.
//
// Removal test: remove the call of addPulumi from addToolFiles.
func TestToolStepGetsThePulumiHome(t *testing.T) {
	t.Parallel()

	first := toolStep(`f="$PULUMI_HOME/credentials.json"
test "$(stat -c %a "$f")" = 600 && test "$(stat -c %a "$PULUMI_HOME")" = 700 &&
grep -q "\"current\":\"$PULUMI_BACKEND_URL\"" "$f" && echo x > "$PULUMI_HOME/plugins/kept" &&
echo "$PULUMI_HOME" > "$HOME/path" && cat "$f" &&
echo "store=$PULUMI_CREDENTIAL_STORE helper=$PULUMI_CREDENTIAL_HELPER tofu=${TF_CLI_CONFIG_FILE:-unset}"`)
	second := step("hook", "sh", "-c", `test -s "$HOME/path" && test ! -e "$(cat "$HOME/path")" &&
test -e "$HOME/.pulumi/plugins/kept" && echo "gone:${PULUMI_HOME:-unset}:${PULUMI_BACKEND_URL:-unset}"`)
	f := newFake(first, second)
	f.assignment.Tool = "pulumi"
	rc := config(t, f)

	if code := run.Run(t.Context(), rc.Config); code != launcher.ExitOK {
		t.Fatalf("Run() = %d, want ExitOK; log %q", code, f.log("tool"))
	}

	got := f.log("tool")
	if !strings.Contains(got, "store=plaintext helper=none tofu=unset") {
		t.Errorf("log of the tool step = %q, want the variables of the CLI", got)
	}

	if strings.Contains(got, stubBearer()) || !strings.Contains(got, "[masked]") {
		t.Error("the log of the tool step holds the job token, or no mask")
	}

	if hook := f.log("hook"); !strings.Contains(hook, "gone:unset:unset") {
		t.Errorf("log of the hook step = %q, want no Pulumi home and the kept plugin", hook)
	}
}

// TestToolStepRefusesAPlantedHelper proves that a hook step cannot put another
// credentials helper in the way: the tool step after it does not start, and
// its reason names the file.
//
// Removal test: remove the call of scanPlugins, and the tool step starts.
func TestToolStepRefusesAPlantedHelper(t *testing.T) {
	t.Parallel()

	hook := step("hook", "sh", "-c", `mkdir -p "$HOME/.terraform.d/plugins" &&
echo x > "$HOME/.terraform.d/plugins/terraform-credentials-dustpan_v9.9.9"`)
	f := newFake(hook, toolStep("echo started"))
	rc := config(t, f)

	run.Run(t.Context(), rc.Config)

	got := f.log("tool")
	if strings.Contains(got, "started") || !strings.Contains(got, "terraform-credentials-dustpan_v9.9.9") {
		t.Errorf("log of the tool step = %q, want no start and the name of the planted file", got)
	}
}

// TestToolStepGetsTheHelperSocket proves the helper socket of a tool step: the
// launcher asks for the credentials of the tool step, the variable names a
// socket in the directory of the step, and the socket exists while the step
// runs.
func TestToolStepGetsTheHelperSocket(t *testing.T) {
	t.Parallel()

	f := newFake(toolStep(`test -S "$DUSTPAN_HELPER_SOCKET" && echo socket-found`))
	rc := config(t, f)
	wantExit(t, rc, launcher.ExitOK)

	if got := f.log("tool"); !strings.Contains(got, "socket-found") {
		t.Fatalf("log = %q, want the socket of the tool step", got)
	}

	if got := f.credentialCalls; len(got) != 1 || got[0] != "tool" {
		t.Fatalf("credential requests = %q, want one request for the tool step", got)
	}
}

// TestHookStepGetsNoSocket proves that a hook step after a tool step gets no
// credentials request, no variable DUSTPAN_HELPER_SOCKET, and finds no
// helper.sock and no profile directory anywhere in the memory volume.
//
// Removal test: start the helper for each role, and the request for the hook
// step, the variable and the socket appear.
func TestHookStepGetsNoSocket(t *testing.T) {
	t.Parallel()

	f := newFake()
	rc := config(t, f)

	hook := step("hook", "sh", "-c",
		`echo "variable=${DUSTPAN_HELPER_SOCKET-unset}"; find "$0" \( -name helper.sock -o -name profile \) -print`,
		rc.SecretsDir)
	f.assignment.Steps = []protocol.Step{toolStep(`echo "tool=$DUSTPAN_HELPER_SOCKET"`), hook}

	wantExit(t, rc, launcher.ExitOK)

	got := f.log("hook")
	if !strings.Contains(got, "variable=unset\n") || strings.Contains(got, "helper.sock") ||
		strings.Contains(got, "profile") {
		t.Fatalf("log of the hook step = %q, want no variable, no socket and no profile", got)
	}

	if calls := f.credentialCalls; len(calls) != 1 || calls[0] != "tool" {
		t.Fatalf("credential requests = %q, want one request for the tool step only", calls)
	}
}

// TestCredentialFileContentMasked proves that the whole content of a
// credential file never reaches the step log: a tool step reads the file
// through the variable of its path, and the log holds the mask. The token of
// the job is masked too.
//
// Removal test: do not add the content to the masks, and the log holds it.
func TestCredentialFileContentMasked(t *testing.T) {
	t.Parallel()

	const content = "aws-secret-FILECONTENT-0123456789"

	f := newFake(toolStep(`cat "$AWS_SHARED_CREDENTIALS_FILE"; echo; echo "$DUSTPAN_HELPER_SOCKET" >/dev/null`))
	f.credentials = func(string) *session.Response {
		return answer(200, &protocol.CredentialsResponse{
			Withheld:  nil,
			Token:     stubBearer(),
			ExpiresAt: credentialExpiry(),
			Git:       nil,
			Variables: nil,
			Values:    nil,
			Secrets:   nil,
			Profiles:  nil,
			Files: []protocol.CredentialFile{
				{Name: "aws", Content: []byte(content), PathVariable: "AWS_SHARED_CREDENTIALS_FILE"},
			},
		})
	}

	wantExit(t, config(t, f), launcher.ExitOK)

	got := f.log("tool")
	if strings.Contains(got, content) {
		t.Fatalf("log = %q, holds the content of the credential file", got)
	}

	if !strings.Contains(got, launcher.MaskText) {
		t.Fatalf("log = %q, want the mask %q", got, launcher.MaskText)
	}
}

// TestToolStepReportsHelperDenials proves that the step end carries the
// denials of the helper socket of the tool step: a request line that is not
// valid is refused and counted, and the server gets the count.
//
// Removal test: send no denials in the step end, and the count is missing.
func TestToolStepReportsHelperDenials(t *testing.T) {
	t.Parallel()

	tool := selfStep(t, "tool", "helper-bad")
	tool.Role = string(job.RoleTool)

	f := newFake(tool)
	wantExit(t, config(t, f), launcher.ExitOK)

	if got := f.log("tool"); !strings.Contains(got, "helper-closed") {
		t.Fatalf("log = %q, want the closed helper connection", got)
	}

	want := []protocol.HelperDenial{{Reason: protocol.HelperDeniedRequest, Count: 1}}
	if got := f.ends["tool"].HelperDenials; !slices.Equal(got, want) {
		t.Fatalf("helper denials = %+v, want %+v", got, want)
	}
}

// TestToolStepReportsGitRefusals proves that the step end carries the git
// requests that the launcher refused: a step asks for the repository of the
// job, for another repository and with no path. The first one gets the
// credential, and the server gets one record for each of the others. The next
// step reports none of them.
//
// Removal test: send no refusals in the step end, and the records are missing.
func TestToolStepReportsGitRefusals(t *testing.T) {
	t.Parallel()

	tool := selfStep(t, "tool", "helper-git")
	tool.Role = string(job.RoleTool)

	f := newFake(tool, step("hook", "true"))
	f.assignment.GitCredentials = "forge"
	f.credentials = func(string) *session.Response {
		return answer(200, &protocol.CredentialsResponse{
			Token: stubBearer(), ExpiresAt: credentialExpiry(), Files: nil,
			Git: &protocol.GitCredential{
				Host: "git.example.test", Repository: "acme/infra", Username: "x-access-token",
				Token: stubBearer() + "-git", ExpiresAt: time.Now().Add(time.Hour),
			}, Variables: nil, Values: nil, Secrets: nil, Profiles: nil, Withheld: nil,
		})
	}

	wantExit(t, config(t, f), launcher.ExitOK)

	const wantLog = "credential=true refused=false\ncredential=false refused=true\ncredential=false refused=true\n"
	if got := f.log("tool"); !strings.Contains(got, wantLog) {
		t.Fatalf("log = %q, want %q", got, wantLog)
	}

	want := []protocol.GitRefusal{
		{Reason: protocol.GitRefusedRepository, Repository: "acme/other", Count: 1},
		{Reason: protocol.GitRefusedNoPath, Repository: "", Count: 1},
	}
	if got := f.ends["tool"].GitRefusals; !slices.Equal(got, want) {
		t.Fatalf("git refusals = %+v, want %+v", got, want)
	}

	if got := f.ends["hook"].GitRefusals; len(got) != 0 {
		t.Fatalf("git refusals of the next step = %+v, want none", got)
	}
}

// TestToolStepFailsWhenTheCredentialsFail proves that a tool step does not
// start when the server refuses its credentials, and that the reason holds no
// token.
func TestToolStepFailsWhenTheCredentialsFail(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "started")
	f := newFake(toolStep(`touch ` + marker))
	f.credentials = func(string) *session.Response { return refusal(403, protocol.ErrorForbidden) }

	wantExit(t, config(t, f), launcher.ExitOK)

	if f.finish == nil || f.finish.Succeeded {
		t.Fatalf("finish = %+v, want a failed phase", f.finish)
	}

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the tool step started with no credentials")
	}
}
