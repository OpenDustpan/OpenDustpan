package run_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// listedAddress is an address that the list program writes.
const listedAddress = "terraform_data.left_by_the_destroy"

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

	f.assignment.Tool, f.assignment.Phase = "opentofu", "apply"

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tofu"), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatalf("write the program: %v", err)
	}

	cfg := config(t, f)
	cfg.Path = dir + string(os.PathListSeparator) + cfg.Path

	return cfg
}

// TestTheLauncherCountsAfterADestroy checks that the launcher reports the managed
// resources that the tool lists, and that the list reaches no log. The program has the
// arguments of the list and the helper socket of the step.
func TestTheLauncherCountsAfterADestroy(t *testing.T) {
	t.Parallel()

	f := newFake(destroyStep("true"), step("after", "true"))
	wantExit(t, tofuConfig(t, f, `[ "$*" = "state list" ] && [ -S "$`+launcher.EnvHelperSocket+`" ] || exit 9
echo `+listedAddress+`
echo data.http.x
echo `+listedAddress+` >&2`), launcher.ExitOK)

	if f.finish == nil || !f.finish.Succeeded || f.finish.ResourcesLeft == nil || *f.finish.ResourcesLeft != 1 {
		t.Fatalf("finish = %+v, log = %q, want a success with the count 1", f.finish, f.log("tool"))
	}

	if log := f.log("tool"); strings.Contains(log, listedAddress) || !strings.Contains(log, "counted 1 managed") {
		t.Fatalf("log = %q, want the count and no address", log)
	}
}

// TestTheLauncherReportsNoCount is the table of an end with no count. The end of the
// step does not change, and the report never has the count 0 for a list that failed.
func TestTheLauncherReportsNoCount(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		step      protocol.Step
		tool      string
		list      string
		succeeded bool
	}{
		"the list fails":            {destroyStep("true"), "opentofu", "exit 1", true},
		"the list is no list":       {destroyStep("true"), "opentofu", "echo nothing to show", true},
		"the list is too long":      {destroyStep("true"), "opentofu", "head -c 16777217 /dev/zero", true},
		"a step without the mark":   {toolStep("true"), "opentofu", "exit 0", true},
		"another tool":              {destroyStep("true"), "pulumi", "exit 0", true},
		"a destroy step that fails": {destroyStep("exit 3"), "opentofu", "exit 0", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFake(tc.step)
			cfg := tofuConfig(t, f, tc.list)
			f.assignment.Tool = tc.tool
			wantExit(t, cfg, launcher.ExitOK)

			if f.finish == nil || f.finish.Succeeded != tc.succeeded || f.finish.ResourcesLeft != nil {
				t.Fatalf("finish = %+v, want succeeded = %t and no count", f.finish, tc.succeeded)
			}
		})
	}
}

// TestAnEmptyListIsTheCountZero checks that the count 0 is in the report, which is
// different from no count.
func TestAnEmptyListIsTheCountZero(t *testing.T) {
	t.Parallel()

	f := newFake(destroyStep("true"))
	wantExit(t, tofuConfig(t, f, "exit 0"), launcher.ExitOK)

	if f.finish == nil || f.finish.ResourcesLeft == nil || *f.finish.ResourcesLeft != 0 {
		t.Fatalf("finish = %+v, want the count 0", f.finish)
	}
}
