package run_test

import (
	"errors"
	"os"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/run"
)

// goodState returns a valid step state with the name name.
func goodState(name string) run.StepState {
	// A fixed time: the test does not read the wall clock.
	stateTime := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)

	return run.StepState{
		Name: name, State: run.StepDone, ExitCode: 0, StartedAt: stateTime, FinishedAt: stateTime,
		LogChunks: 0, LogSHA256: "", NextLogSeq: 0, Reported: false,
	}
}

// writeStateFile writes data as the state file name in dir, as a hostile
// process on the host could.
func writeStateFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	defer func() {
		if err := root.Close(); err != nil {
			t.Errorf("close root: %v", err)
		}
	}()

	if err := root.WriteFile(name, data, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// TestStepStateRefusesHostileName sends names with a path straight to the
// store, as if the check of the caller failed.
func TestStepStateRefusesHostileName(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	dir := parent + "/state"
	store := run.NewStepState(dir)

	for _, name := range []string{"../escape", "a/b", "", ".."} {
		if err := store.Save(goodState(name)); !errors.Is(err, run.ErrStepStateName) {
			t.Errorf("Save(%q) = %v, want ErrStepStateName", name, err)
		}

		if _, err := store.Load(name); !errors.Is(err, run.ErrStepStateName) {
			t.Errorf("Load(%q) = %v, want ErrStepStateName", name, err)
		}
	}

	if _, err := os.Stat(parent + "/escape.json"); err == nil {
		t.Fatal("a hostile name wrote a file outside the directory")
	}
}

// TestStepStateRefusesUnknownState checks that the store fails closed on a
// state that it does not know.
func TestStepStateRefusesUnknownState(t *testing.T) {
	t.Parallel()

	bad := goodState("ok")
	bad.State = "paused"

	if err := run.NewStepState(t.TempDir()).Save(bad); !errors.Is(err, run.ErrStepStateInvalid) {
		t.Fatalf("Save = %v, want ErrStepStateInvalid", err)
	}
}

// TestStepStateRefusesHostileFile checks that the store fails closed on a
// state file that another step owns, that is not JSON, or that is too large.
func TestStepStateRefusesHostileFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := run.NewStepState(dir)

	if err := store.Save(goodState("other")); err != nil {
		t.Fatalf("Save: %v", err)
	}

	cases := map[string][]byte{
		"not JSON":        []byte("{"),
		"too large":       make([]byte, 64<<10+1),
		"another step":    []byte(`{"name":"other","state":"done"}`),
		"unknown fields":  []byte(`[]`),
		"empty file body": nil,
	}

	for name, data := range cases {
		writeStateFile(t, dir, "ok.json", data)

		if _, err := store.Load("ok"); !errors.Is(err, run.ErrStepStateInvalid) {
			t.Errorf("Load of %s = %v, want ErrStepStateInvalid", name, err)
		}
	}
}

// TestStepStateMissingFile checks that a step with no file wraps
// os.ErrNotExist, so that the launcher starts the step.
func TestStepStateMissingFile(t *testing.T) {
	t.Parallel()

	if _, err := run.NewStepState(t.TempDir()).Load("ok"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load = %v, want os.ErrNotExist", err)
	}
}
