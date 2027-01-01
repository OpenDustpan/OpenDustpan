package run_test

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestHostileStepsNeverStart sends steps that each check of the launcher
// refuses, as if the server had stored them. No process starts: the
// program would create the file marker.
func TestHostileStepsNeverStart(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "started")
	touch := []string{"touch", marker}

	withEnv := func(name, value string) protocol.Step {
		s := step("bad", touch...)
		s.Env = map[string]string{name: value}

		return s
	}

	withRole := func(role string) protocol.Step {
		s := step("bad", touch...)
		s.Role = role

		return s
	}

	withDir := func(dir string) protocol.Step {
		s := step("bad", touch...)
		s.Dir = dir

		return s
	}

	cases := []struct {
		name   string
		step   protocol.Step
		reason string
	}{
		{"relative program", step("bad", "./touch", marker), "not a bare name or an absolute path"},
		{"unclean absolute program", step("bad", "/usr/../usr/bin/touch", marker), "not a clean absolute path"},
		{"NUL in an argument", step("bad", "touch", marker+"\x00x"), "NUL byte"},
		{"no program", step("bad"), "no program"},
		{"unknown role", withRole("admin"), "not tool or hook"},
		{"program not on the PATH", step("bad", "no-such-program-here"), "not on the PATH"},
		{"step sets PATH", withEnv("PATH", "/tmp"), "environment of the step is not valid"},
		{"step sets a launcher variable", withEnv("DUSTPAN_JOB_ID", "x"), "environment of the step is not valid"},
		{"step sets a credential", withEnv("AWS_SECRET_ACCESS_KEY", "x"), "environment of the step is not valid"},
		{"directory outside the checkout", withDir("../.."), "not inside the checkout"},
		{"absolute directory", withDir("/etc"), "not inside the checkout"},
		{"missing directory", withDir("net"), "not a directory inside the checkout"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(tc.step)
			wantExit(t, config(t, f), launcher.ExitOK)

			if f.finish == nil || f.finish.Succeeded || !strings.Contains(f.finish.Message, tc.reason) {
				t.Fatalf("finish = %+v, want failed with %q", f.finish, tc.reason)
			}

			if !strings.Contains(f.log("bad"), tc.reason) || f.ends["bad"].ExitCode != -1 {
				t.Fatalf("log = %q, end = %+v; want the reason and the exit code -1", f.log("bad"), f.ends["bad"])
			}

			if _, err := os.Stat(marker); err == nil {
				t.Fatal("the program of a refused step started")
			}
		})
	}
}

// TestToolStepCredentialsFailClosed checks that a tool step whose assignment
// names a profile fails closed: this release cannot deliver the credentials
// of the profile, so the step fails the phase before its program starts. A
// tool step with no profile needs no credentials, and it runs.
func TestToolStepCredentialsFailClosed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		profile string
		refused bool
		reason  string
	}{
		{
			"a profile", "prod", true,
			`this launcher release cannot deliver the credentials of profile "prod"`,
		},
		{
			"a profile with a line feed", "pro\nd", true,
			`this launcher release cannot deliver the credentials of profile "prod"`,
		},
		{
			"a profile with a carriage return", "pro\rd", true,
			`this launcher release cannot deliver the credentials of profile "prod"`,
		},
		{"no profile", "", false, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			marker := filepath.Join(t.TempDir(), "started")

			s := step("plan", "touch", marker)
			s.Role = string(job.RoleTool)

			f := newFake(s)
			f.assignment.Profile = tc.profile
			wantExit(t, config(t, f), launcher.ExitOK)

			if tc.refused {
				checkRefusedToolStep(t, f, marker, tc.reason)
			} else {
				checkToolStepRan(t, f, marker)
			}
		})
	}
}

// checkRefusedToolStep checks the failed phase of a tool step that the
// launcher refused before its program started.
func checkRefusedToolStep(t *testing.T, f *fakeServer, marker, reason string) {
	t.Helper()

	if f.finish == nil || f.finish.Succeeded || f.finish.Message != "step plan: "+reason {
		t.Fatalf("finish = %+v, want failed with %q", f.finish, reason)
	}

	if strings.ContainsAny(f.finish.Message, "\r\n") {
		t.Fatalf("the reason holds CR or LF: %q", f.finish.Message)
	}

	if got := f.log("plan"); got != "dustpan-launcher: "+reason+"\n" {
		t.Fatalf("log = %q, want the note of the refusal", got)
	}

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the program of the tool step started")
	}
}

// checkToolStepRan checks that the tool step started and that the phase
// reports the exit code of its program.
func checkToolStepRan(t *testing.T, f *fakeServer, marker string) {
	t.Helper()

	if f.finish == nil || !f.finish.Succeeded {
		t.Fatalf("finish = %+v, want the phase of the tool step to succeed", f.finish)
	}

	if end := f.ends["plan"]; end.ExitCode != 0 {
		t.Fatalf("end = %+v, want the exit code 0", end)
	}

	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the program of the tool step did not start: %v", err)
	}
}

// TestHostileOutputsFailClosed is the table of the outputs that the launcher
// refuses: the step fails before its program starts.
func TestHostileOutputsFailClosed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		phase   string
		outputs []protocol.Output
		reason  string
	}{
		{
			"an output whose kind holds a line feed", "plan",
			[]protocol.Output{{Kind: "plan\napply", Path: "tfplan", Args: nil, StandardOutput: false, Needed: true}},
			`this launcher release cannot upload output "planapply"`,
		},
		{
			"an output whose kind holds a carriage return", "plan",
			[]protocol.Output{{Kind: "plan\rapply", Path: "tfplan", Args: nil, StandardOutput: false, Needed: false}},
			`this launcher release cannot upload output "planapply"`,
		},
		{
			"a path out of the checkout", "plan",
			[]protocol.Output{{Kind: "plan-apply", Path: "../steps/x", Args: nil, StandardOutput: false, Needed: true}},
			`the path of output "plan-apply" is not inside the directory of the code location`,
		},
		{
			"an absolute path",
			"plan",
			[]protocol.Output{
				{Kind: "plan-apply", Path: "/etc/passwd", Args: nil, StandardOutput: false, Needed: true},
			},
			`the path of output "plan-apply" is not inside the directory of the code location`,
		},
		{
			"one kind twice",
			"plan",
			[]protocol.Output{
				{
					Kind:           "plan-apply",
					Path:           "a",
					Args:           nil,
					StandardOutput: false, Needed: true,
				},
				{Kind: "plan-apply", Path: "b", Args: nil, StandardOutput: false, Needed: true},
			},
			`the phase declares output "plan-apply" more than once`,
		},
		{
			"a plan to apply from a program",
			"plan",
			[]protocol.Output{
				{Kind: "plan-apply", Path: "", Args: []string{"touch", "x"}, StandardOutput: false, Needed: true},
			},
			`the program of output "plan-apply" is not valid`,
		},
		{
			"a program and a path",
			"plan",
			[]protocol.Output{
				{Kind: "plan-display", Path: "plan.json", Args: []string{"true"}, StandardOutput: false, Needed: false},
			},
			`the program of output "plan-display" is not valid`,
		},
		{
			"a relative program",
			"plan",
			[]protocol.Output{
				{Kind: "plan-display", Path: "", Args: []string{"./tofu"}, StandardOutput: false, Needed: false},
			},
			`the program of output "plan-display" is not valid`,
		},
		{
			"an output of an apply phase", "apply",
			[]protocol.Output{{Kind: "plan-apply", Path: "tfplan", Args: nil, StandardOutput: false, Needed: false}},
			`the step declares output "plan-apply", and only a plan phase stores an output`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			marker := filepath.Join(t.TempDir(), "started")

			s := step("bad", "touch", marker)
			s.Outputs = tc.outputs

			f := newFake(s)
			giveCode(t, f)
			f.assignment.Phase = tc.phase
			if tc.name == "a program and a path" {
				// The decoder refuses a second source before any step starts.
				wantExit(t, config(t, f), launcher.ExitUsage)
				if f.finish == nil || f.finish.Succeeded || f.finish.Message != protocol.ErrDisplay.Error() {
					t.Fatal("no phase refusal")
				}
				if _, err := os.Stat(marker); !os.IsNotExist(err) {
					t.Fatal("the invalid output started a program")
				}
				return
			}
			wantExit(t, config(t, f), launcher.ExitOK)

			checkRefusedOutputStep(t, f, marker, tc.reason)
		})
	}
}

// checkRefusedOutputStep checks the failed phase of a step that the
// launcher refused because of one of its outputs.
func checkRefusedOutputStep(t *testing.T, f *fakeServer, marker, reason string) {
	t.Helper()

	if f.finish == nil || f.finish.Succeeded || f.finish.Message != "step bad: "+reason {
		t.Fatalf("finish = %+v, want failed with %q", f.finish, reason)
	}

	if got := f.log("bad"); got != "dustpan-launcher: "+reason+"\n" {
		t.Fatalf("log = %q, want the note of the refusal", got)
	}

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the program of the refused step started")
	}
}

// cancelDuringBegin sets f to answer every renewal with a cancel, and to
// answer the begin of the step only after the renewal loop recorded the
// cancel.
func cancelDuringBegin(f *fakeServer, _ runConfig) {
	delivered := make(chan struct{})
	f.begin = func(string) *session.Response {
		<-delivered

		return nil
	}
	f.renew = func(n int) *session.Response {
		if n >= 2 {
			select {
			case delivered <- struct{}{}:
			default:
			}
		}

		return answer(
			200,
			&protocol.RenewResponse{
				ExpiresAt:   time.Time{},
				Lease:       protocol.FromStd(time.Minute),
				Canceled:    true,
				SessionOpen: false,
			},
		)
	}
}

// loseClaimAtTheBeginCall sets f to answer the begin call of the step with a
// lost claim. The step ends at that call, before the checks that refuse a
// step before its start run: this case covers the begin call, not the check
// of a lost claim in refuseStep.
func loseClaimAtTheBeginCall(f *fakeServer, _ runConfig) {
	f.begin = func(string) *session.Response {
		return refusal(409, protocol.ErrorClaimLost)
	}
}

// stopBeforeTheRun closes cfg.Stop before the run.
func stopBeforeTheRun(_ *fakeServer, cfg runConfig) {
	stop := make(chan struct{})
	close(stop)
	cfg.Stop = stop
}

// TestStopBeforeProcessStart checks that a cancel, a lost claim or a stop
// that arrives before a step starts stops the phase without starting the
// program.
func TestStopBeforeProcessStart(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "started")

	cases := []struct {
		name    string
		change  func(f *fakeServer, cfg runConfig)
		code    launcher.ExitCode
		message string
	}{
		{
			"cancel during the begin of the step",
			cancelDuringBegin,
			launcher.ExitOK,
			"step bad: the job was canceled",
		},
		{
			"claim loss at the begin call",
			loseClaimAtTheBeginCall,
			launcher.ExitClaimLost,
			"",
		},
		{
			"stop closed before the run",
			stopBeforeTheRun,
			launcher.ExitOK,
			"step bad: the launcher got a stop signal",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// The program does not exist. A launcher that starts the step
			// anyway fails at the start, so the reason of the phase differs
			// from the refusal and the test fails deterministically.
			f := newFake(step("bad", "dustpan-no-such-program", marker))
			cfg := config(t, f)
			tc.change(f, cfg)

			wantExit(t, cfg, tc.code)

			if _, err := os.Stat(marker); err == nil {
				t.Fatal("the program of the stopped step started")
			}

			if tc.message == "" {
				if f.finishes != 0 {
					t.Fatalf("finishes = %d, want no report after a lost claim", f.finishes)
				}

				return
			}

			if f.finish == nil || f.finish.Succeeded || f.finish.Message != tc.message {
				t.Fatalf("finish = %+v, want failed with %q", f.finish, tc.message)
			}
		})
	}
}

// TestTheBeginOfAStepComesBeforeItsProcess proves that the server records the
// begin of a step before the program starts. A restore reads a job with no begun
// step as a job that changed nothing, so a program must never start first.
func TestTheBeginOfAStepComesBeforeItsProcess(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		answer  *session.Response
		started bool
	}{
		{"the server records the begin", nil, true},
		{"the server does not record the begin", refusal(400, protocol.ErrorInvalid), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			marker := filepath.Join(t.TempDir(), "started")
			f := newFake(step("apply", "touch", marker))

			f.begin = func(string) *session.Response {
				if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the program ran before the begin of its step: stat = %v", err)
				}

				return tc.answer
			}

			wantExit(t, config(t, f), launcher.ExitOK)

			if _, err := os.Stat(marker); (err == nil) != tc.started {
				t.Errorf("the program started = %t, want %t", err == nil, tc.started)
			}

			if f.finish == nil || f.finish.Succeeded != tc.started {
				t.Errorf("finish = %+v, want succeeded = %t", f.finish, tc.started)
			}
		})
	}
}

// TestALinkOutOfTheCheckoutIsRefused checks the directory of a step through
// a link that leaves the checkout.
func TestALinkOutOfTheCheckoutIsRefused(t *testing.T) {
	t.Parallel()

	s := step("bad", "true")
	s.Dir = "out"

	f := newFake(s)
	cfg := config(t, f)

	if err := os.MkdirAll(filepath.Join(cfg.WorkDir, "checkout"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := os.Symlink(t.TempDir(), filepath.Join(cfg.WorkDir, "checkout", "out")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	wantExit(t, cfg, launcher.ExitOK)

	if f.finish == nil || f.finish.Succeeded || !strings.Contains(f.finish.Message, "inside the checkout") {
		t.Fatalf("finish = %+v, want the directory refused", f.finish)
	}
}

// TestAHostileStepNameIsNeverSent checks that a step name that is not valid
// fails the phase before any call of the step.
func TestAHostileStepNameIsNeverSent(t *testing.T) {
	t.Parallel()

	f := newFake(step("../finish", "true"))
	cfg := config(t, f)
	wantExit(t, cfg, launcher.ExitOK)

	if len(f.begun) != 0 || f.finish == nil || f.finish.Succeeded {
		t.Fatalf("begun = %v, finish = %+v; want no call of the step and a failed phase", f.begun, f.finish)
	}

	if len(cfg.audit.calls) != 1 || cfg.audit.calls[0].reason != "the step name is not valid" {
		t.Fatalf("audit calls = %+v, want one refusal of the hostile name", cfg.audit.calls)
	}
}

func fileSet() *protocol.FileSet {
	return &protocol.FileSet{
		Digest: "sha256:" + strings.Repeat("ab", 32), ManifestSize: 1, TarSize: 1,
		Limits: protocol.FileSetLimits{Manifest: 1, Tar: 1, Content: 1, File: 1, Entries: 1},
	}
}

func TestUnsupportedAssignments(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		change  func(f *fakeServer)
		code    launcher.ExitCode
		message string
	}{
		{
			"submodule",
			func(f *fakeServer) {
				f.assignment.Source = source()
				f.assignment.Source.Submodules = []protocol.Submodule{
					{Path: "mod", Commit: "abc", PackSHA256: "", PackSize: 0},
				}
			},
			launcher.ExitSource, "cannot download a submodule",
		},
		{
			"large file",
			func(f *fakeServer) {
				f.assignment.Source = source()
				f.assignment.Source.LargeFiles = []protocol.LargeFile{{OID: "abc", Size: 1}}
			},
			launcher.ExitSource, "cannot download a submodule or a large file",
		},
		{
			"a phase of another release", func(f *fakeServer) { f.assignment.Phase = "destroy" }, launcher.ExitOK,
			"this launcher release does not know the kind of the phase",
		},
		{
			"a change with no source", func(f *fakeServer) { f.assignment.Phase = "apply" }, launcher.ExitSource,
			"the phase changes resources, and the assignment has no source",
		},
		{
			"a change with a file set", func(f *fakeServer) {
				f.assignment.Phase, f.assignment.FileSet = "apply", fileSet()
			}, launcher.ExitSource, "",
		},
		{
			"source and file set", func(f *fakeServer) {
				f.assignment.Source, f.assignment.FileSet = source(), fileSet()
			}, launcher.ExitSource, "a source snapshot and a file set",
		},
		{
			"variables with no plan step", func(f *fakeServer) { f.assignment.Variables = true }, launcher.ExitOK,
			"no step that runs tofu plan",
		},
		{
			"variables of a Pulumi job", func(f *fakeServer) {
				f.assignment.Tool, f.assignment.Variables = "pulumi", true
				f.assignment.Steps = []protocol.Step{tofuPlanStep()}
			}, launcher.ExitOK, "no step that runs tofu plan",
		},
		{
			"variables in an apply phase", func(f *fakeServer) {
				f.assignment.Phase, f.assignment.Variables = "apply", true
			}, launcher.ExitOK, "outside a plan phase",
		},
		{
			"newer assignment",
			func(f *fakeServer) { f.version = runner.AssignmentVersion + 1 },
			launcher.ExitOK,
			fmt.Sprintf("the version %d", runner.AssignmentVersion+1),
		},
		{"no step", func(f *fakeServer) { f.assignment.Steps = nil }, launcher.ExitOK, "no step"},
		{
			"time limit below zero", func(f *fakeServer) { f.assignment.TimeLimit = -1 }, launcher.ExitOK,
			"the time limit of the phase is not valid",
		},
		{
			"time limit above the largest one",
			func(f *fakeServer) { f.assignment.TimeLimit = protocol.FromStd(job.MaxPhaseTimeout) + 1 },
			launcher.ExitOK,
			"the time limit of the phase is not valid",
		},
		{
			"time limit that overflows",
			func(f *fakeServer) { f.assignment.TimeLimit = math.MaxInt64 },
			launcher.ExitOK,
			"the time limit of the phase is not valid",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(step("ok", "true"))
			tc.change(f)
			cfg := config(t, f)
			if f.assignment.FileSet != nil || f.assignment.Variables {
				f.version = runner.FileSetAssignmentVersion
				run.ReadFileSetVersion(cfg.Config)
			}
			wantExit(t, cfg, tc.code)

			if len(f.begun) != 0 || f.finish == nil || f.finish.Succeeded ||
				!strings.Contains(f.finish.Message, tc.message) {
				t.Fatalf(
					"begun = %v, finish = %+v; want no step and a failed phase with %q",
					f.begun,
					f.finish,
					tc.message,
				)
			}
		})
	}

	f := newFake(step("ok", "true"))
	f.assignment.Sweep = "sweep-1"
	wantExit(t, config(t, f), launcher.ExitInternal)

	if f.finishes != 0 || len(f.begun) != 0 {
		t.Fatal("a sweep began a step or finished")
	}
}

func TestOpenAndReportFailures(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		change func(f *fakeServer)
		token  string
		code   launcher.ExitCode
	}{
		{"handoff not valid", nil, "not-a-token", launcher.ExitHandoff},
		{
			"token refused", func(f *fakeServer) { f.openAnswer = refusal(401, protocol.ErrorTokenUsed) }, handoff,
			launcher.ExitHandoff,
		},
		{
			"release refused", func(f *fakeServer) { f.openAnswer = refusal(426, protocol.ErrorVersionUnsupported) },
			handoff, launcher.ExitVersion,
		},
		{
			"server not available", func(f *fakeServer) { f.openAnswer = refusal(503, protocol.ErrorUnavailable) },
			handoff, launcher.ExitHandoff,
		},
		{
			"finish not stored", func(f *fakeServer) { f.finishAnswer = refusal(503, protocol.ErrorUnavailable) },
			handoff, launcher.ExitUnreported,
		},
		{
			"finish after a lost claim", func(f *fakeServer) { f.finishAnswer = refusal(409, protocol.ErrorClaimLost) },
			handoff, launcher.ExitClaimLost,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(step("ok", "true"))
			if tc.change != nil {
				tc.change(f)
			}

			cfg := config(t, f)
			cfg.Handoff = tc.token
			wantExit(t, cfg, tc.code)
		})
	}
}

func TestARelativeWorkDirIsRefused(t *testing.T) {
	t.Parallel()

	f := newFake(step("ok", "true"))
	cfg := config(t, f)
	cfg.WorkDir = "work"

	wantExit(t, cfg, launcher.ExitSandbox)
}

// source returns the source snapshot of an assignment.
func source() *protocol.Source {
	return &protocol.Source{
		Commit: "abc", ObjectFormat: "sha1", PackSHA256: "", PackSize: 0, Directory: "", Submodules: nil,
		LargeFiles: nil,
	}
}

func TestAssignmentRefusesStandardOutput(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*protocol.Assignment){
		"other tool":  func(a *protocol.Assignment) { a.Tool = "opentofu" },
		"other phase": func(a *protocol.Assignment) { a.Phase = "apply" },
		"other role":  func(a *protocol.Assignment) { a.Steps[0].Role = "hook" },
		"custom":      func(a *protocol.Assignment) { a.Steps[0].Args[0] = "custom" },
		"apply part":  func(a *protocol.Assignment) { a.Steps[0].Outputs[0].Kind = "plan-apply" },
		"needed":      func(a *protocol.Assignment) { a.Steps[0].Outputs[0].Needed = true },
		"missing":     func(a *protocol.Assignment) { a.Steps[0].Outputs = nil },
		"secrets": func(a *protocol.Assignment) {
			a.Steps[0].Outputs = nil
			a.Steps[0].Args = []string{"pulumi", "install", "--show-secrets=true"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := step(
				"preview",
				"pulumi",
				"preview",
				"--non-interactive",
				"--stack=acme/web/dev",
				"--json",
				"--show-sames",
				"--show-replacement-steps",
			)
			s.Role = "tool"
			s.Outputs = []protocol.Output{
				{Kind: "plan-display", StandardOutput: true, Args: nil, Path: "", Needed: false},
			}
			f := newFake(s)
			f.assignment.Tool, f.assignment.Unit, f.assignment.Namespace = "pulumi", "pulumi:acme/web/dev", "acme"
			if err := f.assignment.CheckDisplay(); err != nil {
				t.Fatal(err)
			}
			change(&f.assignment)
			wantExit(t, config(t, f), launcher.ExitUsage)
			if f.finish == nil || f.finish.Succeeded || f.finish.Message != protocol.ErrDisplay.Error() {
				t.Fatalf("finish = %+v", f.finish)
			}
		})
	}
}
