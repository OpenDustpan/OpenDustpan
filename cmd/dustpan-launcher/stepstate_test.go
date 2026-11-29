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
