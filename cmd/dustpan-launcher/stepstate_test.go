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
			name:  "a work directory that does not exist is made with the directory mode",
			work:  absentWork,
			check: checkMadeWithMode,
		},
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

func checkMadeWithMode(t *testing.T, work string, store *run.StepStore, err error) {
	t.Helper()

	if err != nil || store == nil {
		t.Fatalf("newStepState = %v, %v; want a store", store, err)
	}

	for _, dir := range []string{work, filepath.Join(work, stepsDir)} {
		info, statErr := os.Lstat(dir)
		if statErr != nil || !info.IsDir() || info.Mode().Perm() != launcher.ModeDir {
			t.Errorf("%s = %v, %v; want a directory with mode %o", dir, info, statErr, launcher.ModeDir)
		}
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
	if statErr != nil || !info.IsDir() {
		t.Errorf("steps = %v, %v; want a directory", info, statErr)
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
