//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package run

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// countPhase returns a phase of a destroy with a second step after it. The state program
// runs script, and onCount runs right before its start.
func countPhase(t *testing.T, w *fakeWorld, script string, onCount func(r *phaseRun)) (*phaseRun, *guardTransport) {
	t.Helper()

	r, tr, _ := sweepPhase(t, w, "destroy", "second")
	r.sess.Assignment.Tool = tofuTool
	r.sess.Assignment.Steps[0].CountResources = true
	r.sess.Assignment.Steps[0].Timeout = protocol.FromStd(2 * time.Second)
	r.cfg.Grace = func(bool) time.Duration { return 100 * time.Millisecond }

	dir := t.TempDir()
	path := filepath.Join(dir, "tofu")

	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o600); err != nil {
		t.Fatalf("write the program: %v", err)
	}

	if err := syscall.Chmod(path, 0o700); err != nil {
		t.Fatalf("make the program executable: %v", err)
	}

	r.cfg.Path = dir + string(os.PathListSeparator) + r.cfg.Path
	r.start = func(cmd *exec.Cmd) error {
		if cmd.Path == path {
			onCount(r)
		}

		return cmd.Start()
	}

	return r, tr
}

// TestAStateProgramThatDoesNotEndFailsTheStep checks that a process that the launcher
// cannot end stops the phase, also when the state program left it: no next step starts
// beside it. A program that only passes its time gives no count and no failure.
//
// Removal test: return the result of the step for each end of the state program.
func TestAStateProgramThatDoesNotEndFailsTheStep(t *testing.T) {
	t.Parallel()

	const (
		empty = `echo '{"version":4,"serial":1,"lineage":"l1","resources":[]}'`
		slow  = "exec sleep 60"
	)

	survivor := func(w *fakeWorld) func(*phaseRun) {
		return func(*phaseRun) { w.add(77, 1, "left").immune = true }
	}
	noSignal := func(*fakeWorld) func(*phaseRun) {
		return func(r *phaseRun) {
			r.kill = func(pid int, sig syscall.Signal) error {
				return errors.Join(syscall.Kill(pid, sig), syscall.EPERM)
			}
		}
	}

	for name, tc := range map[string]struct {
		script  string
		onCount func(*fakeWorld) func(*phaseRun)
		begins  int
	}{
		"a process that stays":                {empty, survivor, 1},
		"a process that stays after the time": {slow, survivor, 1},
		"a signal that fails":                 {empty, noSignal, 1},
		"a program that passes its time":      {slow, func(*fakeWorld) func(*phaseRun) { return func(*phaseRun) {} }, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(1)
			r, tr := countPhase(t, w, tc.script, tc.onCount(w))
			fin := r.runSteps(t.Context())

			tr.mu.Lock()
			begins := tr.begins
			tr.mu.Unlock()

			if fin.Succeeded != (tc.begins > 1) || fin.ResourcesLeft != nil || begins != tc.begins {
				t.Fatalf("finish = %+v, begins = %d; want %d begins and no count", fin, begins, tc.begins)
			}
		})
	}
}

// TestNoCountStartsAfterALostClaim checks that a claim that ends during a complete
// destroy starts no state program, and that the result of the destroy stays a success:
// the late result reports it.
//
// Removal test: do not read the reason of the end in countAfter. The refused start of the
// state program then fails the step.
func TestNoCountStartsAfterALostClaim(t *testing.T) {
	t.Parallel()

	started := false
	r, _ := countPhase(t, newWorld(1), "exit 0", func(*phaseRun) { started = true })
	log := launcher.NewMasker(func([]byte) error { return nil })
	done := stepResult{exitCode: 0, reason: ""}

	r.markLost()

	res := r.countAfter(t.Context(), &r.sess.Assignment.Steps[0], exec.CommandContext(t.Context(), "true"), log, done)
	if res != done || started || r.resourcesLeft != nil {
		t.Errorf("result = %+v, started %t, count %+v; want the result of the step and no start",
			res, started, r.resourcesLeft)
	}
}
