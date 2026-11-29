package run_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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

type claimStepAudit struct {
	entries []claimStepAuditEntry
}

func (a *claimStepAudit) RecordStepRefusal(_ context.Context, claim, step, reason string) error {
	a.entries = append(a.entries, claimStepAuditEntry{claim: claim, step: step, reason: reason})
	return nil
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
			wantExit(t, config(t, f), launcher.ExitOK)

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
		})
	}
}

func TestLauncherReportExitAfterRestart(t *testing.T) {
	t.Parallel()

	t.Run("duplicate report refused", func(t *testing.T) {
		t.Parallel()

		f := newFake(step("ok", "true"))
		f.endErr = refusal(409, protocol.ErrorConflict)
		wantExit(t, config(t, f), launcher.ExitOK)
		if f.finishes != 1 {
			t.Fatalf("finishes = %d, want 1", f.finishes)
		}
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

	t.Run("stream resume from next sequence", func(t *testing.T) {
		t.Parallel()

		f := newFake(step("log", "echo", "hello"))
		f.logErr[0] = refusal(503, protocol.ErrorUnavailable)
		cfg := config(t, f)
		cfg.Retry = time.Millisecond
		wantExit(t, cfg, launcher.ExitOK)
		if got := f.log("log"); got != "hello\n" {
			t.Fatalf("log = %q", got)
		}
		if len(f.logs["log"]) < 1 {
			t.Fatalf("chunks = %v", f.logs["log"])
		}
	})
}

// TestLauncherRestartReportsStoredExitOnce proves that a launcher that
// restarts reads the step state file, starts no step twice, and reports the
// stored exit once.
func TestLauncherRestartReportsStoredExitOnce(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		state    string
		wantExit int
		wantMsg  string
	}{
		{"done step", run.StepDone, 7, ""},
		{"running step", run.StepRunning, -1, "the launcher restarted before the step ended"},
		{"starting step", run.StepStarting, -1, "the launcher restarted before the step ended"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkRestart(t, tc.state, tc.wantExit, tc.wantMsg)
		})
	}
}

// checkRestart stores a step state, runs the launcher, and checks that the
// step did not start again and that the server got the stored exit once.
func checkRestart(t *testing.T, stateName string, wantCode int, wantMsg string) {
	t.Helper()

	marker := filepath.Join(t.TempDir(), "started")
	state := run.NewStepState(t.TempDir())

	stored := run.StepState{
		Name: "ok", State: stateName, ExitCode: 7,
		StartedAt: time.Now().UTC(), FinishedAt: time.Now().UTC(),
		LogChunks: 0, LogSHA256: "", NextLogSeq: 0, Reported: false,
	}
	if err := state.Save(stored); err != nil {
		t.Fatalf("save: %v", err)
	}

	f := newFake(step("ok", "touch", marker))
	cfg := config(t, f)
	cfg.StepState = state
	wantExit(t, cfg, launcher.ExitOK)

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the step started a second time")
	}

	if end, ok := f.ends["ok"]; !ok || end.ExitCode != wantCode {
		t.Fatalf("ends = %+v, want one exit code %d", f.ends, wantCode)
	}

	if wantMsg != "" && (f.finish == nil || !strings.Contains(f.finish.Message, wantMsg)) {
		t.Fatalf("finish = %+v, want %q", f.finish, wantMsg)
	}

	got, err := state.Load("ok")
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
	if len(audit.entries) == 0 {
		t.Fatal("want audit entry with claim and step")
	}
	e := audit.entries[0]
	if e.claim == "" || e.step != "bad" {
		t.Fatalf("audit entry = %+v, want claim and step=bad", e)
	}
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
