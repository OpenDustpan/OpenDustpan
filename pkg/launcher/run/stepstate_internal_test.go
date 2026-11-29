package run

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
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

// TestDecodeStepStateRefusesDataAfterTheObject sends a valid state object with
// hostile data after it. Each row is refused as an invalid state file.
func TestDecodeStepStateRefusesDataAfterTheObject(t *testing.T) {
	t.Parallel()

	const object = `{"claim":"job-1.plan","name":"ok","state":"running"}`

	if _, err := decodeStepState([]byte(object + "\n")); err != nil {
		t.Fatalf("decode a clean object: %v", err)
	}

	for name, data := range map[string]string{
		"closing brace":   object + `}`,
		"closing bracket": object + `]`,
		"second object":   object + ` {}`,
		"junk":            object + ` junk`,
		"second value":    object + ` 1`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := decodeStepState([]byte(data)); !errors.Is(err, ErrStepStateInvalid) {
				t.Fatalf("err = %v, want ErrStepStateInvalid", err)
			}
		})
	}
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

// TestBootIDInRefusesHostileContent gives the read of the boot ID a /proc
// root in a test directory, as if the host gave a hostile boot ID file. Only
// a boot ID of lowercase hex digits and '-' is read; any other content is an
// error and gives no boot ID.
func TestBootIDInRefusesHostileContent(t *testing.T) {
	t.Parallel()

	const good = "0123abcd-0000-0000-0000-000000000000"

	tests := []struct {
		name string
		data string
		want string
	}{
		{"good", good + "\n", good},
		{"path", "../x\n", ""},
		{"upper case", "0123ABCD-0000-0000-0000-000000000000\n", ""},
		{"too long", good + "0\n", ""},
		{"empty", "", ""},
		{"space inside", "0123abcd 0000\n", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := bootIDIn(procWithBootID(t, tt.data))
			if tt.want != "" {
				if err != nil || got != tt.want {
					t.Fatalf("bootIDIn = %q, %v; want %q", got, err, tt.want)
				}

				return
			}

			if !errors.Is(err, errProcessStartUnknown) || got != "" {
				t.Fatalf("bootIDIn = %q, %v; want errProcessStartUnknown", got, err)
			}
		})
	}
}

// procWithBootID returns the root of a test directory that has the layout of
// /proc, with data as the boot ID file. The test closes the root when it
// ends.
func procWithBootID(t *testing.T, data string) *os.Root {
	t.Helper()

	dir := t.TempDir()
	random := filepath.Join(dir, "sys", "kernel", "random")

	if err := os.MkdirAll(random, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(random, "boot_id"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	proc, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := proc.Close(); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	})

	return proc
}

// TestStatStartTicksRefusesHostileContent sends each content of a
// /proc/<pid>/stat file straight to the parse, as if the host gave a short or
// malformed file. Only content with a name and a decimal start time at field
// 22 gives a start time.
func TestStatStartTicksRefusesHostileContent(t *testing.T) {
	t.Parallel()

	// The fields 3 to 21: 19 fields before the start time.
	before := strings.Repeat("0 ", statStartField)

	tests := []struct {
		name string
		data string
		want string
	}{
		{"good", "42 (a b) c) " + before + "12345 6 7\n", "12345"},
		{"no name", "42 a " + before + "12345\n", ""},
		{"empty", "", ""},
		{"one field short", "42 (sh) " + strings.Repeat("0 ", statStartField-1), ""},
		{"start time not digits", "42 (sh) " + before + "12a45\n", ""},
		{"negative start time", "42 (sh) " + before + "-1\n", ""},
		{"start time too long", "42 (sh) " + before + strings.Repeat("9", maxStartTick+1) + "\n", ""},
		{"path in start time", "42 (sh) " + before + "../1\n", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := statStartTicks([]byte(tt.data))
			if tt.want != "" {
				if err != nil || got != tt.want {
					t.Fatalf("statStartTicks = %q, %v; want %q", got, err, tt.want)
				}

				return
			}

			if !errors.Is(err, ErrStepStateInvalid) || got != "" {
				t.Fatalf("statStartTicks = %q, %v; want ErrStepStateInvalid", got, err)
			}
		})
	}
}
