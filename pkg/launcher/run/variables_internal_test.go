package run

import (
	"errors"
	"os"
	"os/exec"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// runWithOneVariable returns a run with one run variable in a plan phase of an OpenTofu
// job, its step that runs tofu plan, and the command of the step. dir is the
// directory of the step.
func runWithOneVariable(t *testing.T, dir string) (*phaseRun, protocol.Step, *exec.Cmd) {
	t.Helper()

	r := guardRun(t, newGuardTransport(), assignmentOf("job-1", string(job.PhasePlan)))
	r.stepDirPath = dir
	r.identity = stepIdentity{user: nil, self: testOwner(t), exe: ""}

	vars, err := launcher.NewRunVariables([]launcher.RunVariable{{Name: "a", Value: "1"}})
	if err != nil {
		t.Fatalf("NewRunVariables: %v", err)
	}

	r.variables = vars

	step := stepOf()
	step.Role, step.Args = string(job.RoleTool), []string{"tofu", "plan"}

	cmd := exec.CommandContext(t.Context(), "tofu")
	cmd.Args = slices.Clone(step.Args)

	return r, step, cmd
}

// TestAddVariablesOnlyToAPlan proves that only a tool step of a plan phase gets
// the file, when no other check ran before.
//
// Removal test: remove the check of the phase, the role or the tool from
// takesVariables.
func TestAddVariablesOnlyToAPlan(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		change func(a *protocol.Assignment, s *protocol.Step)
		want   int
	}{
		"plan":        {func(*protocol.Assignment, *protocol.Step) {}, 3},
		"apply phase": {func(a *protocol.Assignment, _ *protocol.Step) { a.Phase = string(job.PhaseApply) }, 2},
		"hook step":   {func(_ *protocol.Assignment, s *protocol.Step) { s.Role = string(job.RoleHook) }, 2},
		"other tool":  {func(a *protocol.Assignment, _ *protocol.Step) { a.Tool = "pulumi" }, 2},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			r, step, cmd := runWithOneVariable(t, dir)
			tc.change(&r.sess.Assignment, &step)

			if err := r.addVariables(&step, cmd); err != nil {
				t.Fatalf("addVariables: %v", err)
			}

			files, err := os.ReadDir(dir)
			if err != nil {
				t.Fatalf("read the directory: %v", err)
			}

			if len(cmd.Args) != tc.want || len(files) != tc.want-len(step.Args) {
				t.Errorf("arguments = %q, files = %v, want %d arguments", cmd.Args, files, tc.want)
			}
		})
	}
}

// TestAddVariablesFailsClosed proves that a step does not get the argument when
// the file cannot be safe: the step has no directory, a file or a link is at the
// path, or another user owns the file after the write.
//
// Removal test: remove the check of the directory, or the call of checkStepFile.
func TestAddVariablesFailsClosed(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(t *testing.T, r *phaseRun){
		"no directory":       func(_ *testing.T, r *phaseRun) { r.stepDirPath = "" },
		"relative directory": func(_ *testing.T, r *phaseRun) { r.stepDirPath = "." },
		"link at the path": func(t *testing.T, r *phaseRun) {
			t.Helper()

			if err := os.Symlink("/dev/null", r.stepDirPath+"/"+launcher.FileRunVariables); err != nil {
				t.Fatalf("make the link: %v", err)
			}
		},
		"file of another user": func(_ *testing.T, r *phaseRun) { r.identity.self.UID++ },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r, step, cmd := runWithOneVariable(t, t.TempDir())
			change(t, r)

			if err := r.addVariables(&step, cmd); err == nil || len(cmd.Args) != len(step.Args) {
				t.Errorf("addVariables = %v, arguments %q, want an error and no argument", err, cmd.Args)
			}

			if r.stepDirPath == "" && !errors.Is(r.addVariables(&step, cmd), ErrStepRefused) {
				t.Error("no directory: want ErrStepRefused")
			}
		})
	}
}
