//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package run_test

import (
	"errors"
	"io/fs"
	"os"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/run"
)

// TestStepStateRefusesHostileStepID proves that the store never uses a step
// name that job.ValidStepName refuses as a file name, and touches no file.
func TestStepStateRefusesHostileStepID(t *testing.T) {
	t.Parallel()

	tests := []string{"../x", "a/b", "/etc/passwd", "", "Foo", "foo_bar"}

	for _, name := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkHostileStepID(t, name)
		})
	}
}

// TestStepStoreRefusesABadState proves that Store checks the state values
// itself: a valid name and an exit code above the bound make no file.
func TestStepStoreRefusesABadState(t *testing.T) {
	t.Parallel()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the steps root: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the steps root: %v", closeErr)
		}
	})

	store := run.NewStepState(root)

	err = store.Store("step", run.StepState{
		Name: "step", State: "done", ExitCode: 256, Reason: "", StartedAt: "", FinishedAt: "",
		NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0, PidStart: "",
		BootID: "", Sid: 0, Reported: false, CleanupMode: "", SweepFailure: "",
	})
	if !errors.Is(err, run.ErrStepState) {
		t.Fatalf("Store = %v, want ErrStepState", err)
	}

	entries, readErr := fs.ReadDir(root.FS(), ".")
	if readErr != nil {
		t.Fatalf("read the steps root: %v", readErr)
	}

	if len(entries) != 0 {
		t.Fatalf("the store made the files %v for a refused state", entries)
	}
}

// checkHostileStepID checks that one hostile name is refused and no file is
// made.
func checkHostileStepID(t *testing.T, name string) {
	t.Helper()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the steps root: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the steps root: %v", closeErr)
		}
	})

	store := run.NewStepState(root)

	err = store.Store(name, run.StepState{
		Name: name, State: "done", ExitCode: 0, Reason: "", StartedAt: "", FinishedAt: "",
		NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0, PidStart: "",
		BootID: "", Sid: 0, Reported: false, CleanupMode: "", SweepFailure: "",
	})
	if !errors.Is(err, run.ErrStepID) {
		t.Fatalf("Store(%q) = %v, want ErrStepID", name, err)
	}

	entries, readErr := fs.ReadDir(root.FS(), ".")
	if readErr != nil {
		t.Fatalf("read the steps root: %v", readErr)
	}

	if len(entries) != 0 {
		t.Fatalf("the store made the files %v for the name %q", entries, name)
	}
}
