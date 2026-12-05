package run

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// TestBootIDInRefusesHostileContent checks that the boot ID of a stored
// process start is an allowlist of lower case hex digits and hyphens. A
// slash or a dot would change the path or the file name meaning.
func TestBootIDInRefusesHostileContent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		pidStart string
		want     bool
	}{
		{"a boot ID", "0123abcd-0000:42", true},
		{"a slash", "0123abcd/0000:42", false},
		{"a dot", "0123abcd.0000:42", false},
		{"upper case", "0123ABCD:42", false},
		{"no start", "0123abcd", false},
		{"empty", "", false},
		{"empty boot ID", ":42", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, got := bootIDIn(tt.pidStart)
			if got != tt.want {
				t.Fatalf("bootIDIn(%q) = %t, want %t", tt.pidStart, got, tt.want)
			}
		})
	}
}

// TestStepStateRefusesHostileFile checks that a state file that the launcher
// did not write fails closed, also when its name leads outside the store.
func TestStepStateRefusesHostileFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		file  string
		state string
		want  error
	}{
		{
			"a slash in the boot ID",
			"step", `{"name":"step","state":"running","exitCode":-1,"nextLogSeq":0,"logChunks":0,` +
				`"pidStart":"0123abcd/0000:42","bootID":"0123abcd/0000"}`,
			ErrStepState,
		},
		{
			"a dot in the boot ID",
			"step", `{"name":"step","state":"running","exitCode":-1,"nextLogSeq":0,"logChunks":0,` +
				`"pidStart":"0123abcd.0000:42","bootID":"0123abcd.0000"}`,
			ErrStepState,
		},
		{
			"an unknown state",
			"step", `{"name":"step","state":"gone","exitCode":0,"nextLogSeq":0,"logChunks":0}`, ErrStepState,
		},
		{
			"a negative sequence",
			"step", `{"name":"step","state":"done","exitCode":0,"nextLogSeq":-1,"logChunks":0}`, ErrStepState,
		},
		{
			"a bad name",
			"../escape", `{"name":"../escape","state":"done","exitCode":0,"nextLogSeq":0,"logChunks":0}`, ErrStepID,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatalf("open the root: %v", err)
			}
			t.Cleanup(func() {
				if closeErr := root.Close(); closeErr != nil {
					t.Errorf("close the root: %v", closeErr)
				}
			})

			store := NewStepState(root)

			if !strings.Contains(tt.file, "/") {
				if err = root.WriteFile(tt.file, []byte(tt.state), 0o600); err != nil {
					t.Fatalf("write the hostile state: %v", err)
				}
			}

			_, err = store.Load(tt.file)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Load = %v, want %v", err, tt.want)
			}

			if strings.Contains(tt.file, "/") {
				if _, statErr := root.Stat("escape"); statErr == nil {
					t.Fatal("the store made a file outside its directory")
				}
			}
		})
	}
}

// TestStepStateRootRefusesEscape checks that a name that leaves the steps
// directory is refused even before the os root sees it.
func TestStepStateRootRefusesEscape(t *testing.T) {
	t.Parallel()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the root: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the root: %v", closeErr)
		}
	})

	store := NewStepState(root)

	err = store.Store("../escape", StepState{Name: "../escape", State: stepDone})
	if !errors.Is(err, ErrStepID) {
		t.Fatalf("Store = %v, want ErrStepID", err)
	}

	if _, statErr := root.Stat("escape"); statErr == nil {
		t.Fatal("the store made a file outside its directory")
	}
}

// TestScanGroupMembersFailsClosed checks that a failed read of one stat file
// gives no group list at all: a partial list could leave an orphan running.
func TestScanGroupMembersFailsClosed(t *testing.T) {
	t.Parallel()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the root: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the root: %v", closeErr)
		}
	})

	if err = root.Mkdir("1234", 0o700); err != nil {
		t.Fatalf("make the process directory: %v", err)
	}

	if err = root.Mkdir("1234/stat", 0o700); err != nil {
		t.Fatalf("make the stat directory: %v", err)
	}

	members, err := scanGroupMembers(root, 1234)
	if err == nil {
		t.Fatal("scanGroupMembers = nil error, want a failure of the stat read")
	}

	if members != nil {
		t.Fatalf("scanGroupMembers = %v, want no partial list", members)
	}
}

// TestScanGroupMembersRefusesNonPositivePID checks that an entry that is not
// a process ID, such as 0 or -1, is never a member of a group.
func TestScanGroupMembersRefusesNonPositivePID(t *testing.T) {
	t.Parallel()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the root: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the root: %v", closeErr)
		}
	})

	stat := "S 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 42"

	for _, pid := range []string{"0", "-1"} {
		if err = root.Mkdir(pid, 0o700); err != nil {
			t.Fatalf("make the process directory %q: %v", pid, err)
		}

		if err = root.WriteFile(pid+"/stat", []byte(pid+" (process) "+stat), 0o600); err != nil {
			t.Fatalf("write the stat file %q: %v", pid, err)
		}
	}

	members, err := scanGroupMembers(root, 42)
	if err != nil {
		t.Fatalf("scanGroupMembers = %v", err)
	}

	if len(members) != 0 {
		t.Fatalf("scanGroupMembers = %v, want no member for 0 and -1", members)
	}

	for _, pgid := range []int{0, -1} {
		members, err = scanGroupMembers(root, pgid)
		if err != nil || len(members) != 0 {
			t.Fatalf("scanGroupMembers(%d) = %v, %v; want no member", pgid, members, err)
		}
	}
}
