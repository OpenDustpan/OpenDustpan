package run

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestKeptOutputKnowsItsEnd checks that an output counts as complete only when
// the launcher read its end, and that the limit holds.
func TestKeptOutputKnowsItsEnd(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		src          io.Reader
		limit, size  int64
		ended, large bool
	}{
		{"complete", strings.NewReader("abcd"), 4, 4, true, false},
		{"above the limit", strings.NewReader("abcde"), 4, 4, true, true},
		{"closed before its end", io.MultiReader(strings.NewReader("ab"), closedReader{}), 4, 2, false, false},
		{"closed above the limit", io.MultiReader(strings.NewReader("abcde"), closedReader{}), 4, 4, false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			k, err := newKeptOutput(t.TempDir())
			if err != nil {
				t.Fatalf("newKeptOutput: %v", err)
			}

			defer closeQuietly(k.file)

			k.limit = tc.limit

			if err := k.readFrom(tc.src); (err == nil) != tc.ended {
				t.Fatalf("readFrom = %v, want ended %v", err, tc.ended)
			}

			if k.size != tc.size || k.ended != tc.ended || k.large != tc.large {
				t.Fatalf("size, ended, large = %d, %v, %v, want %d, %v, %v", k.size, k.ended, k.large, tc.size,
					tc.ended, tc.large)
			}
		})
	}
}

// closedReader is a pipe that the launcher closed before its end.
type closedReader struct{}

func (closedReader) Read([]byte) (int, error) { return 0, os.ErrClosed }

// TestKeptOutputHasNoName checks that the file of an output has mode 0600 and
// that no path leads to it.
func TestKeptOutputHasNoName(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	k, err := newKeptOutput(dir)
	if err != nil {
		t.Fatalf("newKeptOutput: %v", err)
	}

	defer closeQuietly(k.file)

	info, err := k.file.Stat()
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("stat = %v, %v, want mode 0600", info, err)
	}

	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Fatalf("entries = %v, %v, want none", left, err)
	}

	if _, err := newKeptOutput(dir + "/missing"); !errors.Is(err, ErrPlanFile) {
		t.Fatalf("newKeptOutput in a missing directory = %v, want ErrPlanFile", err)
	}
}

// TestKeepOutputRefusesAnIncompleteOutput checks that an output whose end the
// launcher did not read is never a plan, also when the program ended with
// success.
func TestKeepOutputRefusesAnIncompleteOutput(t *testing.T) {
	t.Parallel()

	k := &keptOutput{file: nil, limit: 4, size: 2, ended: false, large: false, full: false}
	if err := k.check("plan-display"); err == nil || !strings.Contains(err.Error(), "did not read the complete") {
		t.Fatalf("check = %v, want the refusal of an incomplete output", err)
	}
}

// TestValidOutputProgram sends hostile outputs to the check alone.
func TestValidOutputProgram(t *testing.T) {
	t.Parallel()

	good := protocol.Output{
		Kind:           "plan-display",
		Path:           "",
		Args:           []string{"tofu", "show"},
		StandardOutput: false,
		Needed:         false,
	}
	if !validOutputProgram(good) {
		t.Fatal("the check refuses a good program")
	}

	for name, change := range map[string]func(o *protocol.Output){
		"the plan to apply":   func(o *protocol.Output) { o.Kind = "plan-apply" },
		"standard output too": func(o *protocol.Output) { o.StandardOutput = true },
		"a path too":          func(o *protocol.Output) { o.Path = "plan.json" },
		"a relative path":     func(o *protocol.Output) { o.Args = []string{"bin/tofu"} },
		"a NUL byte":          func(o *protocol.Output) { o.Args = []string{"tofu", "a\x00"} },
		"no program":          func(o *protocol.Output) { o.Args = []string{""} },
	} {
		o := good
		change(&o)

		if validOutputProgram(o) {
			t.Errorf("the check accepts %s", name)
		}
	}
}

// readLimit is the limit of the reader in TestAFullDiskDoesNotBlockTheProgram.
const readLimit = 1 << 20

// TestAFullDiskDoesNotBlockTheProgram checks that the launcher reads the output
// to its end after a write that failed, and that the reason names the storage.
func TestAFullDiskDoesNotBlockTheProgram(t *testing.T) {
	t.Parallel()

	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("needs /dev/full: %v", err)
	}

	defer closeQuietly(full)

	k := &keptOutput{file: full, limit: readLimit, size: 0, ended: false, large: false, full: false}
	src := strings.NewReader(strings.Repeat("x", readLimit/2))

	if err := k.readFrom(src); !errors.Is(err, ErrPlanFile) {
		t.Fatalf("readFrom = %v, want ErrPlanFile", err)
	}

	if src.Len() != 0 {
		t.Fatalf("%d bytes are not read, want 0", src.Len())
	}

	if err := k.check("plan-display"); err == nil || !strings.Contains(err.Error(), "could not write output") {
		t.Fatalf("check = %v, want the failed write", err)
	}
}

// keepIn runs keepOutputs after the step last, and returns the error, the number
// of the outputs and the log.
func keepIn(t *testing.T, r *phaseRun, last *protocol.Step) (int, string, error) {
	t.Helper()

	var text strings.Builder

	log := launcher.NewMasker(func(b []byte) error {
		text.Write(b)

		return nil
	})

	kept, err := r.keepOutputs(t.Context(), last, log)
	defer kept.close()

	closeErr := log.Close()
	if closeErr != nil {
		t.Fatalf("close the log: %v", closeErr)
	}

	return len(kept), text.String(), err
}

// planRun returns a run of a plan phase with steps.
func planRun(t *testing.T, steps ...protocol.Step) *phaseRun {
	t.Helper()

	a := assignmentOf("", "")
	a.Steps = steps

	return guardRun(t, newGuardTransport(), a)
}

// displayFrom returns a step whose readable plan comes from the program args.
func displayFrom(name string, args ...string) protocol.Step {
	s := stepOf()
	s.Name, s.Timeout = name, protocol.FromStd(time.Minute)
	s.Outputs = []protocol.Output{{Kind: "plan-display", Path: "", Args: args, StandardOutput: false, Needed: false}}

	return s
}

// TestKeepOutputsRefusesHostilePrograms sends hostile outputs of a step that an
// earlier launcher ran. That step never came to the check before a start.
func TestKeepOutputsRefusesHostilePrograms(t *testing.T) {
	t.Parallel()

	forged := displayFrom("one", "echo", "forged")
	forged.Outputs[0].Kind = "plan-apply"

	for name, steps := range map[string][]protocol.Step{
		"the plan to apply":     {forged, displayFrom("two", "true")},
		"a relative path":       {displayFrom("one", "bin/tofu"), stepOf()},
		"a kind that is double": {displayFrom("one", "echo", "a"), displayFrom("two", "echo", "b")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			kept, text, err := keepIn(t, planRun(t, steps...), &steps[1])
			if err == nil || !strings.Contains(err.Error(), "is not valid") || kept != 0 || text != "" {
				t.Fatalf("error = %v, outputs = %d, log = %q, want a refusal and no start", err, kept, text)
			}
		})
	}
}

// credentialRun returns a run whose step plan ended and left credential files,
// and the path of their directory.
func credentialRun(t *testing.T) (*phaseRun, *protocol.Step, string) {
	t.Helper()

	step := displayFrom("plan", "true")
	r := planRun(t, step)

	if err := r.beginStepDir(0); err != nil {
		t.Fatalf("beginStepDir: %v", err)
	}

	name := filepath.Base(r.stepDirPath)
	if err := r.stepRootDir.WriteFile(name+"/credentials", []byte("secret"), 0o600); err != nil {
		t.Fatalf("write the credentials: %v", err)
	}

	return r, &step, filepath.Join(r.stepRootDir.Name(), name)
}

// TestKeepOutputsRemovesTheCredentials checks that the program starts with a new
// step directory that has no credential file, and that the end of the step
// removes this directory.
func TestKeepOutputsRemovesTheCredentials(t *testing.T) {
	t.Parallel()

	r, step, dir := credentialRun(t)

	// The step is not in the local state, so the start of the program fails: the
	// test reads what the launcher did before it.
	if _, text, err := keepIn(t, r, step); err == nil || !strings.Contains(text, `runs ["true"]`) {
		t.Fatalf("error = %v, log = %q, want the program that does not start", err, text)
	}

	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("entries of the directory = %v, %v, want an empty directory", entries, err)
	}

	if err := r.endStepDir(0); err != nil {
		t.Fatalf("endStepDir = %v, want nil", err)
	}
}

// TestNoProgramStartsAfterMovedCredentials checks that no program starts when the
// step moved its directory, or a file of it, to another place in the step root.
//
// Removal test: remove the directory in dropCredentials without the checks of
// removeStepDir.
func TestNoProgramStartsAfterMovedCredentials(t *testing.T) {
	t.Parallel()

	for name, from := range map[string]string{"a file": "credentials", "the directory": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r, step, dir := credentialRun(t)
			if err := os.Rename(filepath.Join(dir, from), filepath.Join(filepath.Dir(dir), "moved")); err != nil {
				t.Fatalf("move: %v", err)
			}

			if _, text, err := keepIn(t, r, step); err == nil || text != "" || !r.sandboxFailed() {
				t.Fatalf("error = %v, log = %q, sandbox failed = %v; want a failed sandbox and no start", err, text,
					r.sandboxFailed())
			}
		})
	}
}

// TestNoProgramStartsBesideCredentials checks that no program starts when the
// launcher cannot remove the credential files.
func TestNoProgramStartsBesideCredentials(t *testing.T) {
	t.Parallel()

	r, step, _ := credentialRun(t)
	if err := r.stepRootDir.Close(); err != nil {
		t.Fatalf("close the step root: %v", err)
	}

	if _, text, err := keepIn(t, r, step); err == nil || text != "" || !r.sandboxFailed() {
		t.Fatalf("error = %v, log = %q, sandbox failed = %v; want a failed sandbox and no start", err, text,
			r.sandboxFailed())
	}
}

// TestNoProgramStartsWithoutItsDirectory checks that no program starts when the
// new step directory fails its check after the removal of the old one.
//
// Removal test: ignore the error of makeStepDir in dropCredentials.
func TestNoProgramStartsWithoutItsDirectory(t *testing.T) {
	t.Parallel()

	r, step, _ := credentialRun(t)
	// The new directory belongs to the user of the test, and not to this one.
	r.identity.self.UID++

	if _, text, err := keepIn(t, r, step); err == nil || text != "" || !r.sandboxFailed() {
		t.Fatalf("error = %v, log = %q, sandbox failed = %v; want a failed sandbox and no start", err, text,
			r.sandboxFailed())
	}
}

// TestOutputProgramIsAPartOfTheLastStep checks the step that runs a program.
func TestOutputProgramIsAPartOfTheLastStep(t *testing.T) {
	t.Parallel()

	step := displayFrom("plan", "tofu", "show")
	step.Dir, step.ChangesResources = "net", true

	last := stepOf()
	last.Name, last.Timeout = "last", protocol.FromStd(time.Second)

	got := outputProgram(&step, &last, step.Outputs[0])
	if got.Name != "last" || got.Timeout != last.Timeout || got.Dir != "net" || got.Outputs != nil ||
		!slices.Equal(got.Args, []string{"tofu", "show"}) || got.ChangesResources {
		t.Fatalf("program = %+v, want a part of the last step with its time, no output and no change", got)
	}

	if step.Name != "plan" || len(step.Outputs) != 1 {
		t.Fatalf("step = %+v, want no change", step)
	}
}

// TestRunOutputRefusesAnotherUser gives a command with another credential to
// the start of a program.
func TestRunOutputRefusesAnotherUser(t *testing.T) {
	t.Parallel()

	step := displayFrom("plan", "true")
	r := planRun(t, step)
	log := launcher.NewMasker(func([]byte) error { return nil })

	cmd := exec.CommandContext(t.Context(), "true")
	cmd.SysProcAttr = new(syscall.SysProcAttr)
	cmd.SysProcAttr.Credential = &syscall.Credential{Uid: 1, Gid: 1, Groups: nil, NoSetGroups: false}

	res := r.runOutput(t.Context(), &step, cmd, nil, log)
	if cmd.Process != nil || res.reason != "the step command does not run as the user of the launcher." {
		t.Fatalf("result = %+v, started = %v, want a refusal", res, cmd.Process != nil)
	}

	if n := guardRefusals(t, r); n != 1 {
		t.Fatalf("refusals = %d, want 1", n)
	}
}

// TestAProgramNeedsTimeOfItsStep checks that no program starts after a step that
// used all its time.
func TestAProgramNeedsTimeOfItsStep(t *testing.T) {
	t.Parallel()

	step := displayFrom("plan", "echo", "{}")
	step.Timeout = protocol.FromStd(-time.Second)

	kept, text, err := keepIn(t, planRun(t, step), &step)
	if err == nil || !strings.Contains(err.Error(), "no time left") || kept != 0 || text != "" {
		t.Fatalf("error = %v, outputs = %d, log = %q, want a refusal and no start", err, kept, text)
	}
}

// TestRunOutputDropsTheErrorOutput checks that the error output of a program goes
// to the null device, and not to the launcher.
func TestRunOutputDropsTheErrorOutput(t *testing.T) {
	t.Parallel()

	step := displayFrom("plan", "true")
	r := planRun(t, step)

	if err := r.store.Store(step.Name, newStartingState(step.Name, guardClock())); err != nil {
		t.Fatalf("store the state: %v", err)
	}

	k, err := newKeptOutput(t.TempDir())
	if err != nil {
		t.Fatalf("newKeptOutput: %v", err)
	}

	defer closeQuietly(k.file)

	cmd, err := r.command(&step)
	if err != nil {
		t.Fatalf("command: %v", err)
	}

	log := launcher.NewMasker(func([]byte) error { return nil })

	// A nil Stderr is the null device.
	if res := r.runOutput(t.Context(), &step, cmd, k, log); cmd.Process == nil || cmd.Stderr != nil {
		t.Fatalf("result = %+v, started = %v, error output = %v, want a start and none", res, cmd.Process != nil,
			cmd.Stderr)
	}
}

func TestLauncherRefusesStandardOutput(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*protocol.Assignment, *protocol.Step){
		"capture unavailable": nil,
		"tool":                func(a *protocol.Assignment, _ *protocol.Step) { a.Tool = "opentofu" },
		"phase":               func(a *protocol.Assignment, _ *protocol.Step) { a.Phase = "apply" },
		"part":                func(_ *protocol.Assignment, s *protocol.Step) { s.Outputs[0].Kind = "plan-apply" },
		"role":                func(_ *protocol.Assignment, s *protocol.Step) { s.Role = "hook" },
		"custom":              func(_ *protocol.Assignment, s *protocol.Step) { s.Name = "custom" },
		"path":                func(_ *protocol.Assignment, s *protocol.Step) { s.Outputs[0].Path = "plan" },
		"program":             func(_ *protocol.Assignment, s *protocol.Step) { s.Outputs[0].Args = []string{"true"} },
		"missing":             func(_ *protocol.Assignment, s *protocol.Step) { s.Outputs = nil },
		"secrets": func(_ *protocol.Assignment, s *protocol.Step) {
			s.Outputs = nil
			s.Args = []string{"pulumi", "install", "--show-secrets"}
		},
		"save": func(_ *protocol.Assignment, s *protocol.Step) {
			s.Outputs = nil
			s.Args = []string{"pulumi", "preview", "--save-plan=x"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := stepOf()
			st.Name, st.Role = "preview", "tool"
			st.Args = []string{
				"pulumi",
				"preview",
				"--non-interactive",
				"--stack=acme/web/dev",
				"--json",
				"--show-sames",
				"--show-replacement-steps",
			}
			st.Outputs = []protocol.Output{
				{Kind: "plan-display", StandardOutput: true, Args: nil, Path: "", Needed: false},
			}
			valid := assignmentOf("job-1", "plan")
			valid.Tool, valid.Unit, valid.Steps = "pulumi", "pulumi:acme/web/dev", []protocol.Step{st}
			r := guardRun(t, newGuardTransport(), valid)
			a := &r.sess.Assignment
			s := &a.Steps[0]
			if change != nil {
				change(a, s)
			}
			err := r.checkOutputs(s)
			want := protocol.ErrDisplay.Error()
			if change == nil {
				want = "cannot capture"
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("start check = %v, want %s", err, want)
			}
		})
	}
}
