package run

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// internalStore returns a step store on the directory dir, which exists. The
// test closes its root when it ends.
func internalStore(t *testing.T, dir string) *StepStore {
	t.Helper()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open the step state root: %v", err)
	}

	store := NewStepState(root)

	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close the step state root: %v", err)
		}
	})

	return store
}

// TestStepStateRootRefusesEscape calls the file functions of the store
// without the step ID check, as if that check failed: the os.Root alone must
// refuse a name with ".." and a symlink that leaves the steps directory.
func TestStepStateRootRefusesEscape(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	steps := filepath.Join(parent, "steps")
	outside := filepath.Join(parent, "outside")

	for _, dir := range []string{steps, outside, filepath.Join(steps, "job-1.plan")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	secret := filepath.Join(outside, "secret.json")
	if err := os.WriteFile(secret, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(outside, filepath.Join(steps, "job-1.plan", "link")); err != nil {
		t.Fatal(err)
	}

	store := internalStore(t, steps)

	for _, name := range []string{"../escape.json", "job-1.plan/../../escape.json", "job-1.plan/link/escape.json"} {
		if err := writeAtomic(store.root, name, []byte("x")); err == nil {
			t.Errorf("writeAtomic(%q) = nil, want the root to refuse the name", name)
		}
	}

	for _, name := range []string{"../outside/secret.json", "job-1.plan/link/secret.json"} {
		if _, err := readLimited(store.root, name); err == nil {
			t.Errorf("readLimited(%q) = nil, want the root to refuse the name", name)
		}
	}

	for _, path := range []string{
		filepath.Join(parent, "escape.json"), filepath.Join(parent, "escape.json.tmp"),
		filepath.Join(outside, "escape.json"), filepath.Join(outside, "escape.json.tmp"),
	} {
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("%s exists; a file was written outside the steps directory", path)
		}
	}
}

// TestProcStartTicksRefusesAProcessIDThatIsNotPositive sends the process IDs
// 0 and -1 straight to the read of /proc, as if ownsGroup did not check them.
// Without the check, the names "0/stat" and "-1/stat" would reach /proc and
// fail with another error, or on a host with no /proc with the error of the
// missing root.
func TestProcStartTicksRefusesAProcessIDThatIsNotPositive(t *testing.T) {
	t.Parallel()

	for _, pid := range []int{0, -1} {
		if _, err := procStartTicks(pid); !errors.Is(err, ErrStepStateInvalid) {
			t.Errorf("procStartTicks(%d) = %v, want ErrStepStateInvalid", pid, err)
		}
	}
}
