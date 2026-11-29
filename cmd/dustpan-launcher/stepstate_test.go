package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
)

// stepStateCase is one case of TestNewStepStateFailsClosed.
type stepStateCase struct {
	name string
	// work returns the work directory of the case. It can make files in it.
	work func(t *testing.T) string
	// check checks the result and the file system after the call.
	check func(t *testing.T, work string, store *run.StepStore, err error)
}

func TestNewStepStateFailsClosed(t *testing.T) {
	t.Parallel()

	tests := []stepStateCase{
		{
			name:  "a file named steps returns an error and makes no directory",
			work:  workWithStepsFile,
			check: checkStepsFileStays,
		},
		{
			name:  "a work directory that does not exist returns an error and makes none",
			work:  absentWork,
			check: checkMadeNone,
		},
		{name: "the root of the file system returns an error", work: rootWork, check: checkRootRefused},
		{name: "a good directory returns a store", work: goodWork, check: checkGoodStore},
		{name: "a relative work directory returns an error", work: relativeWork, check: checkRelativeRefused},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			work := tt.work(t)
			store, err := newStepState(work)
			tt.check(t, work, store, err)
		})
	}
}

func workWithStepsFile(t *testing.T) string {
	t.Helper()

	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, stepsDir), []byte("x"), launcher.ModeFile); err != nil {
		t.Fatal(err)
	}

	return work
}

func checkStepsFileStays(t *testing.T, work string, store *run.StepStore, err error) {
	t.Helper()

	if err == nil || store != nil {
		t.Errorf("newStepState = %v, %v; want an error and no store", store, err)
	}

	info, statErr := os.Lstat(filepath.Join(work, stepsDir))
	if statErr != nil || !info.Mode().IsRegular() {
		t.Errorf("steps = %v, %v; want the regular file to stay", info, statErr)
	}
}

func absentWork(t *testing.T) string {
	t.Helper()

	return filepath.Join(t.TempDir(), "absent", "work")
}

func checkMadeNone(t *testing.T, work string, store *run.StepStore, err error) {
	t.Helper()

	if err == nil || store != nil {
		t.Errorf("newStepState = %v, %v; want an error and no store", store, err)
	}

	if _, statErr := os.Lstat(work); statErr == nil {
		t.Errorf("%s exists; want no directory made", work)
	}
}

func rootWork(t *testing.T) string {
	t.Helper()

	return "/"
}

func checkRootRefused(t *testing.T, _ string, store *run.StepStore, err error) {
	t.Helper()

	if !errors.Is(err, errWorkDirRoot) || store != nil {
		t.Errorf("newStepState = %v, %v; want errWorkDirRoot and no store", store, err)
	}
}

func goodWork(t *testing.T) string {
	t.Helper()

	return t.TempDir()
}

func checkGoodStore(t *testing.T, work string, store *run.StepStore, err error) {
	t.Helper()

	if err != nil || store == nil {
		t.Fatalf("newStepState = %v, %v; want a store", store, err)
	}

	info, statErr := os.Lstat(filepath.Join(work, stepsDir))
	if statErr != nil || !info.IsDir() || info.Mode().Perm() != launcher.ModeDir {
		t.Errorf("steps = %v, %v; want a directory with mode %o", info, statErr, launcher.ModeDir)
	}

	if err := store.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
}

func TestNewStepStateAcceptsAnExistingStepsDirectory(t *testing.T) {
	t.Parallel()

	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, stepsDir), launcher.ModeDir); err != nil {
		t.Fatal(err)
	}

	store, err := newStepState(work)
	if err != nil || store == nil {
		t.Fatalf("newStepState = %v, %v; want a store", store, err)
	}

	if err := store.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
}

func relativeWork(t *testing.T) string {
	t.Helper()

	return "work/../../x"
}

func checkRelativeRefused(t *testing.T, _ string, store *run.StepStore, err error) {
	t.Helper()

	if !errors.Is(err, errWorkDirRelative) || store != nil {
		t.Errorf("newStepState = %v, %v; want errWorkDirRelative and no store", store, err)
	}
}

// TestRunModeMissingWorkDirStopsLauncher gives the step state of run mode a
// work directory that does not exist. prepareStepState is the step of runMode
// that returns before run.Run: it must return the sandbox exit code and no
// store, so that no step begins. The log names the directory and the flag
// --work-dir, and the launcher makes no directory.
func TestRunModeMissingWorkDirStopsLauncher(t *testing.T) {
	t.Parallel()

	work := filepath.Join(t.TempDir(), "absent")

	var buf bytes.Buffer

	store, code := prepareStepState(work, newLogger(&buf))
	if code != launcher.ExitSandbox || store != nil {
		t.Fatalf("prepareStepState = %v, %d; want no store and exit code %d", store, code, launcher.ExitSandbox)
	}

	out := buf.String()
	for _, want := range []string{work, "--work-dir", errWorkDirMissing.Error()} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q does not name %q", out, want)
		}
	}

	if _, statErr := os.Lstat(work); statErr == nil {
		t.Errorf("%s exists; want no directory made", work)
	}
}

// wantOneRefusalLine checks the result of prepareStepState for a work
// directory that the launcher refuses before it runs a step: no store, the
// sandbox exit code and one log line that holds each text of want. The
// launcher has no audit sink before the server, so the log is the record.
func wantOneRefusalLine(t *testing.T, work string, want ...string) {
	t.Helper()

	var buf bytes.Buffer

	store, code := prepareStepState(work, newLogger(&buf))
	if code != launcher.ExitSandbox || store != nil {
		t.Fatalf("prepareStepState = %v, %d; want no store and exit code %d", store, code, launcher.ExitSandbox)
	}

	out := buf.String()

	lines := 0
	for range strings.Lines(out) {
		lines++
	}

	if lines != 1 {
		t.Errorf("log %q holds %d lines, want 1", out, lines)
	}

	for _, text := range want {
		if !strings.Contains(out, text) {
			t.Errorf("log %q does not hold %q", out, text)
		}
	}
}

// TestRunModeOpenWorkDirFails gives the step state of run mode a work
// directory that the launcher cannot use: a path that is a file, a relative
// path and the root of the file system. Each one stops the launcher with the
// sandbox exit code and no store, so that no step runs, and writes one log
// line with the value and the flag --work-dir.
func TestRunModeOpenWorkDirFails(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "work")
	if err := os.WriteFile(file, []byte("x"), launcher.ModeFile); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		work   string
		reason string
	}{
		{"a work directory that cannot be opened", file, "open the work directory"},
		{"a relative work directory", "work/../../x", errWorkDirRelative.Error()},
		{"the root of the file system", "/", errWorkDirRoot.Error()},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			wantOneRefusalLine(t, tt.work, tt.work, "--work-dir", tt.reason)
		})
	}
}

// TestRunModeStepsMkdirFails gives the step state of run mode a work
// directory that cannot hold the steps directory: a directory of the proc
// file system, which refuses a new directory also to the root user. The
// launcher stops with the sandbox exit code and no store, writes one log line
// that names the directory and the flag --work-dir, and runs no step.
func TestRunModeStepsMkdirFails(t *testing.T) {
	t.Parallel()

	const work = "/proc/self"

	if _, err := os.Stat(work); err != nil {
		t.Skip("the host has no /proc file system")
	}

	wantOneRefusalLine(t, work, work, "make the step state directory", "--work-dir")
}

func TestLogAuditWritesTheRefusal(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	audit := logAudit{log: newLogger(&buf)}

	if err := audit.RecordStepRefusal(t.Context(), "claim-1", "build", "program not allowed"); err != nil {
		t.Fatalf("RecordStepRefusal = %v, want nil", err)
	}

	out := buf.String()
	for _, want := range []string{"claim-1", "build", "program not allowed"} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q does not hold %q", out, want)
		}
	}

	records := 0

	for line := range strings.Lines(out) {
		if strings.Contains(line, "step refused") {
			records++
		}
	}

	if records != 1 {
		t.Errorf("log %q holds %d step refused records, want 1", out, records)
	}
}

// TestCloseRootClosesAnOpenRoot checks the close of newStepState on its
// error path: a missing root is not an error, and an open root is closed, so
// that no method of it works after the close.
func TestCloseRootClosesAnOpenRoot(t *testing.T) {
	t.Parallel()

	if err := closeRoot(nil); err != nil {
		t.Fatalf("closeRoot(nil) = %v, want nil", err)
	}

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	if err := closeRoot(root); err != nil {
		t.Fatalf("closeRoot = %v, want nil", err)
	}

	if _, err := root.Stat("."); err == nil {
		t.Fatal("the root works after closeRoot, want it closed")
	}
}
