package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
)

// TestRunModeMissingWorkDirStopsLauncher proves that a work directory that
// does not exist stops the launcher with the sandbox exit code, names the
// directory and --work-dir, and calls no session.
func TestRunModeMissingWorkDirStopsLauncher(t *testing.T) {
	t.Parallel()

	var messages bytes.Buffer

	called := false
	runPhase := func(context.Context, *run.Config) launcher.ExitCode {
		called = true

		return launcher.ExitOK
	}

	missing := filepath.Join(t.TempDir(), "missing")
	log := slog.New(slog.NewTextHandler(&messages, nil))
	code := runModeWith(argsOf(missing), log, run.NewLogMask(), runPhase, noProbe)

	if code != launcher.ExitSandbox {
		t.Fatalf("runMode = %d, want ExitSandbox; messages: %s", code, messages.String())
	}

	if called {
		t.Fatal("runMode opened a session for a missing work directory")
	}

	text := messages.String()
	if !strings.Contains(text, missing) || !strings.Contains(text, "--work-dir") {
		t.Fatalf("messages = %q, want the directory %q and --work-dir", text, missing)
	}

	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("the launcher made the work directory %q", missing)
	}
}

// TestRunModeOpenWorkDirFails proves that a relative work directory and the
// root stop the launcher before any step. Both directories exist, so only
// the IsAbs and Clean guards of newStepState can refuse them.
func TestRunModeOpenWorkDirFails(t *testing.T) {
	t.Parallel()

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
		// wantError is the text that the guard of newStepState writes. It
		// tells the guard from a later failure of the file system.
		wantError string
	}{
		{"relative", relative, "is not an absolute path"},
		{"root", "/", "is the root"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkRunModeRefusesWorkDir(t, tt.workDir, tt.wantError)
		})
	}
}

// checkRunModeRefusesWorkDir checks that runMode refuses workDir with the
// sandbox exit code, opens no session, and that the guard of newStepState
// alone writes the text wantError. The directory exists, so the refusal is
// not a file system error and not the privilege of the run.
func checkRunModeRefusesWorkDir(t *testing.T, workDir, wantError string) {
	t.Helper()

	var messages bytes.Buffer

	called := false
	runPhase := func(context.Context, *run.Config) launcher.ExitCode {
		called = true

		return launcher.ExitOK
	}

	log := slog.New(slog.NewTextHandler(&messages, nil))
	code := runModeWith(argsOf(workDir), log, run.NewLogMask(), runPhase, noProbe)
	if code != launcher.ExitSandbox {
		t.Fatalf("runMode = %d, want ExitSandbox; messages: %s", code, messages.String())
	}

	if called {
		t.Fatal("runMode opened a session for a refused work directory")
	}

	text := messages.String()
	if !strings.Contains(text, workDir) || !strings.Contains(text, "--work-dir") {
		t.Fatalf("messages = %q, want the value %q and --work-dir", text, workDir)
	}

	_, stateErr := newStepState(workDir)
	if stateErr == nil || !strings.Contains(stateErr.Error(), wantError) {
		t.Fatalf("newStepState(%q) = %v, want the text %q", workDir, stateErr, wantError)
	}
}

// TestRunModeStepsMkdirFails proves that a work directory that cannot hold
// the steps directory stops the launcher before any step.
func TestRunModeStepsMkdirFails(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(workDir, "steps"), []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write the file steps: %v", err)
	}

	var messages bytes.Buffer

	called := false
	runPhase := func(context.Context, *run.Config) launcher.ExitCode {
		called = true

		return launcher.ExitOK
	}

	log := slog.New(slog.NewTextHandler(&messages, nil))
	code := runModeWith(argsOf(workDir), log, run.NewLogMask(), runPhase, noProbe)
	if code != launcher.ExitSandbox {
		t.Fatalf("runMode = %d, want ExitSandbox; messages: %s", code, messages.String())
	}

	if called {
		t.Fatal("runMode opened a session when the steps directory failed")
	}

	if !strings.Contains(messages.String(), "--work-dir") {
		t.Fatalf("messages = %q, want --work-dir", messages.String())
	}
}

// TestNewStepStateFailsClosed proves that the store fails closed on a work
// directory that does not exist or cannot hold the steps directory.
func TestNewStepStateFailsClosed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		setup   func(t *testing.T, workDir string)
		wantErr bool
	}{
		{"a missing work directory", removeWorkDir, true},
		{"a file named steps", writeStepsFile, true},
		{"an existing steps directory", makeStepsDir, false},
		{"a good work directory", func(*testing.T, string) {}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			workDir := t.TempDir()
			tt.setup(t, workDir)

			if tt.wantErr {
				checkNewStepStateFails(t, workDir)

				return
			}

			checkNewStepState(t, workDir)
		})
	}
}

// removeWorkDir removes the work directory of a test case.
func removeWorkDir(t *testing.T, workDir string) {
	t.Helper()

	if err := os.Remove(workDir); err != nil {
		t.Fatalf("remove the work directory: %v", err)
	}
}

// writeStepsFile puts a regular file named steps in the work directory.
func writeStepsFile(t *testing.T, workDir string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(workDir, "steps"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write the file steps: %v", err)
	}
}

// makeStepsDir makes the steps directory in the work directory.
func makeStepsDir(t *testing.T, workDir string) {
	t.Helper()

	if err := os.Mkdir(filepath.Join(workDir, "steps"), 0o700); err != nil {
		t.Fatalf("make the steps directory: %v", err)
	}
}

// TestNewStepStateRefusesABadPath proves that newStepState refuses a
// relative work directory and the root, and that the error names
// --work-dir.
func TestNewStepStateRefusesABadPath(t *testing.T) {
	t.Parallel()

	for _, workDir := range []string{"relative-work", "/"} {
		t.Run(workDir, func(t *testing.T) {
			t.Parallel()

			_, err := newStepState(workDir)
			if err == nil {
				t.Fatalf("newStepState(%q) = nil error, want a refusal", workDir)
			}

			if !strings.Contains(err.Error(), "--work-dir") {
				t.Fatalf("newStepState(%q) = %v, want --work-dir in the text", workDir, err)
			}
		})
	}
}

// checkNewStepStateFails checks that newStepState refuses the work directory.
func checkNewStepStateFails(t *testing.T, workDir string) {
	t.Helper()

	if _, err := newStepState(workDir); err == nil {
		t.Fatal("newStepState = nil error, want a failure")
	}
}

// checkNewStepState checks that newStepState accepts the work directory.
func checkNewStepState(t *testing.T, workDir string) {
	t.Helper()

	state, err := newStepState(workDir)
	if err != nil {
		t.Fatalf("newStepState = %v", err)
	}

	if state == nil {
		t.Fatal("newStepState = nil store")
	}

	if closeErr := state.Close(); closeErr != nil {
		t.Fatalf("close the store: %v", closeErr)
	}
}

// TestLogAuditWritesTheRefusal proves that a refusal reaches the launcher
// log with the claim, the step and the reason.
func TestLogAuditWritesTheRefusal(t *testing.T) {
	t.Parallel()

	var messages bytes.Buffer

	log := slog.New(slog.NewTextHandler(&messages, nil))

	if err := (logAudit{log: log}).RecordStepRefusal(t.Context(), "job-1/plan", "step", "a bad program"); err != nil {
		t.Fatalf("RecordStepRefusal = %v", err)
	}

	text := messages.String()
	for _, want := range []string{"job-1/plan", "step", "a bad program"} {
		if !strings.Contains(text, want) {
			t.Fatalf("messages = %q, want %q", text, want)
		}
	}
}

// argsOf returns the launcher arguments of a run with workDir.
func argsOf(workDir string) *launcher.Args {
	return &launcher.Args{
		Mode: launcher.ModeRun, Server: "https://dustpan.example.com", Handoff: "", Coordinator: "", CAFile: "",
		TokenFile: "", WorkDir: workDir, SecretsDir: "", Dest: "", HelperArgs: nil, StepUser: nil,
		AllowTLS12: false, TLS12Destinations: nil,
	}
}

// errWorkClose and errStepsClose are the failures of the test closers.
var (
	errWorkClose  = errors.New("work close failed")
	errStepsClose = errors.New("steps close failed")
)

// TestNewStepStateCloseFails checks that a failed close of the work root
// makes newStepState return no store and an error that names the work
// directory, and that the steps root is closed too.
func TestNewStepStateCloseFails(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()

	var closed []io.Closer
	closeRoots := func(work, steps io.Closer) error {
		closed = append(closed, work, steps)

		return errWorkClose
	}

	state, err := newStepStateWith(workDir, closeRoots)
	if state != nil {
		t.Fatalf("newStepStateWith = %v, want no store", state)
	}

	if !errors.Is(err, errWorkClose) {
		t.Fatalf("newStepStateWith = %v, want the close error", err)
	}

	if !strings.Contains(err.Error(), workDir) {
		t.Fatalf("newStepStateWith = %v, want the work directory %q in the text", err, workDir)
	}

	if len(closed) != 2 {
		t.Fatalf("closed = %v, want the work root and the steps root", closed)
	}

	for _, c := range closed {
		if err := c.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Fatalf("close the root a second time: %v", err)
		}
	}
}

// TestCloseWorkRoots checks that a failed close of the work root closes the
// steps root too and keeps both errors. It also checks that a good close
// leaves the steps root open for the store.
func TestCloseWorkRoots(t *testing.T) {
	t.Parallel()

	t.Run("a failed close", func(t *testing.T) {
		t.Parallel()

		work := &testCloser{err: errWorkClose, closed: false}
		steps := &testCloser{err: errStepsClose, closed: false}

		err := closeWorkRoots(work, steps)
		if !errors.Is(err, errWorkClose) || !errors.Is(err, errStepsClose) {
			t.Fatalf("closeWorkRoots = %v, want both errors", err)
		}

		if !work.closed || !steps.closed {
			t.Fatalf("closed = %t, %t; want both roots closed", work.closed, steps.closed)
		}
	})

	t.Run("a good close", func(t *testing.T) {
		t.Parallel()

		work := &testCloser{err: nil, closed: false}
		steps := &testCloser{err: nil, closed: false}

		if err := closeWorkRoots(work, steps); err != nil {
			t.Fatalf("closeWorkRoots = %v, want nil", err)
		}

		if !work.closed || steps.closed {
			t.Fatalf("closed = %t, %t; want the work root closed and the steps root open", work.closed, steps.closed)
		}
	})
}

// testCloser records its close and returns err.
type testCloser struct {
	err    error
	closed bool
}

func (c *testCloser) Close() error {
	c.closed = true

	return c.err
}

// noProbe is the isolation probe of a test that does not probe: the claim is
// not proxied.
func noProbe(*launcher.Args, *slog.Logger) launcher.ExitCode { return launcher.ExitOK }
