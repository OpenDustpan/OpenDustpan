package run_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// leftValue is a value in the state that the state program writes.
const leftValue = "a-value-of-the-state"

// leftState returns a state with the list resources.
func leftState(resources string) string {
	return `{"version":4,"serial":7,"lineage":"l1","resources":[` + resources + `]}`
}

// destroyStep returns the tool step of a destroy that the server marked for the count.
func destroyStep(script string) protocol.Step {
	s := toolStep(script)
	s.ChangesResources, s.CountResources = true, true

	return s
}

// tofuConfig returns the config of f with a program tofu that runs script, for an
// apply phase of an OpenTofu unit.
func tofuConfig(t *testing.T, f *fakeServer, script string) runConfig {
	t.Helper()

	giveCode(t, f)
	f.assignment.Tool, f.assignment.Phase = "opentofu", "apply"

	dir := t.TempDir()
	path := filepath.Join(dir, "tofu")

	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o600); err != nil {
		t.Fatalf("write the program: %v", err)
	}

	if err := syscall.Chmod(path, 0o700); err != nil {
		t.Fatalf("make the program executable: %v", err)
	}

	cfg := config(t, f)
	cfg.Path = dir + string(os.PathListSeparator) + cfg.Path

	return cfg
}

// countOf returns the count in the finish of a phase that succeeded, or -1 for no count.
func countOf(f *fakeServer) int64 {
	if f.finish == nil || !f.finish.Succeeded || f.finish.ResourcesLeft == nil || f.finish.ResourcesLeft.Count == nil {
		return -1
	}

	return *f.finish.ResourcesLeft.Count
}

// TestTheLauncherCountsAfterADestroy checks that the launcher reports the managed
// resources in the state that the tool writes, with the name of that state, and that the
// state reaches no log. The program has its arguments and the helper socket of the step.
func TestTheLauncherCountsAfterADestroy(t *testing.T) {
	t.Parallel()

	state := leftState(`{"mode":"managed","instances":[{"attributes":{"v":"` + leftValue + `"}}]},` +
		`{"mode":"data","instances":[{}]}`)

	f := newFake(destroyStep("true"), step("after", "true"))
	wantExit(t, tofuConfig(t, f, `[ "$*" = "state pull" ] && [ -S "$`+launcher.EnvHelperSocket+`" ] || exit 9
echo '`+state+`'
echo `+leftValue+` >&2`), launcher.ExitOK)

	if n := countOf(f); n != 1 || f.finish.ResourcesLeft.State != workspace.StateName(7, "l1") {
		t.Fatalf("finish = %+v, count = %d, log = %q, want a success with the count 1", f.finish, n, f.log("tool"))
	}

	if log := f.log("tool"); strings.Contains(log, leftValue) || !strings.Contains(log, "counted 1 managed") {
		t.Fatalf("log = %q, want the count and no value of the state", log)
	}
}

// TestTheLauncherReportsNoCount is the table of an end with no count. The end of the
// step does not change, and the report never has the count 0 for a state that the
// launcher did not read.
func TestTheLauncherReportsNoCount(t *testing.T) {
	t.Parallel()

	const none = "echo '" + `{"version":4,"serial":7,"lineage":"l1","resources":[]}` + "'"

	for name, tc := range map[string]struct {
		step      protocol.Step
		tool      string
		pull      string
		succeeded bool
	}{
		"the program fails":         {destroyStep("true"), "opentofu", none + "; exit 1", true},
		"no output":                 {destroyStep("true"), "opentofu", "exit 0", true},
		"the output is no state":    {destroyStep("true"), "opentofu", "echo nothing to show", true},
		"the output is too long":    {destroyStep("true"), "opentofu", none + "; head -c 33554432 /dev/zero | tr '\\0' ' '", true},
		"a step without the mark":   {toolStep("true"), "opentofu", none, true},
		"another tool":              {destroyStep("true"), "pulumi", none, true},
		"a destroy step that fails": {destroyStep("exit 3"), "opentofu", none, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFake(tc.step)
			cfg := tofuConfig(t, f, tc.pull)
			f.assignment.Tool = tc.tool
			wantExit(t, cfg, launcher.ExitOK)

			if f.finish == nil || f.finish.Succeeded != tc.succeeded || f.finish.ResourcesLeft != nil {
				t.Fatalf("finish = %+v, want succeeded = %t and no count", f.finish, tc.succeeded)
			}

			if log := f.log("tool"); !tc.succeeded && strings.Contains(log, "state") {
				t.Fatalf("log = %q, want no read of the state after a failed step", log)
			}
		})
	}
}

// TestAnEmptyStateIsTheCountZero checks that the count 0 is in the report, which is
// different from no count.
func TestAnEmptyStateIsTheCountZero(t *testing.T) {
	t.Parallel()

	f := newFake(destroyStep("true"))
	wantExit(t, tofuConfig(t, f, "echo '"+leftState("")+"'"), launcher.ExitOK)

	if n := countOf(f); n != 0 {
		t.Fatalf("finish = %+v, count = %d, want the count 0", f.finish, n)
	}
}
