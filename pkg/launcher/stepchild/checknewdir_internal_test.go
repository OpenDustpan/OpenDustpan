package stepchild

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestCheckNewDirRefuses sends one hostile new directory at a time straight to
// checkNewDir, as if the mkdir and every other layer had passed it. Each row
// changes one field of a correct directory.
//
// Removal test: remove one clause of the condition of checkNewDir, and its row
// passes.
func TestCheckNewDirRefuses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// make makes the entry at path.
		make func(t *testing.T, path string)
		// euidShift is added to the user of the process that the check sees.
		euidShift int
		// wantOwner says that the refusal is ErrOwner. A row that the open
		// refuses gives another error.
		wantOwner bool
		refused   bool
	}{
		{name: "a correct directory", make: mkDir(0o700), wantOwner: false, refused: false},
		{name: "another user", make: mkDir(0o700), euidShift: 1, wantOwner: true, refused: true},
		{name: "mode 0750", make: mkDir(0o750), wantOwner: true, refused: true},
		{name: "mode 0701", make: mkDir(0o701), wantOwner: true, refused: true},
		{name: "mode 0500", make: mkDir(0o500), wantOwner: true, refused: true},
		{name: "the setuid bit", make: mkDir(0o700 | fs.ModeSetuid), wantOwner: true, refused: true},
		{name: "the setgid bit", make: mkDir(0o700 | fs.ModeSetgid), wantOwner: true, refused: true},
		{name: "the sticky bit", make: mkDir(0o700 | fs.ModeSticky), wantOwner: true, refused: true},
		{name: "a regular file", make: mkFile, wantOwner: false, refused: true},
		{name: "a link to a correct directory", make: mkLink, wantOwner: false, refused: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "entry")
			tt.make(t, path)

			in := &IO{Sys: System{Euid: func() int { return os.Geteuid() + tt.euidShift }}}

			err := checkNewDir(path, in)
			if !tt.refused {
				if err != nil {
					t.Fatalf("checkNewDir = %v, want no error", err)
				}

				return
			}

			if err == nil {
				t.Fatal("checkNewDir = nil, want a refusal")
			}

			if tt.wantOwner != errors.Is(err, ErrOwner) {
				t.Fatalf("checkNewDir = %v, want ErrOwner = %t", err, tt.wantOwner)
			}
		})
	}
}

// mkDir returns a function that makes a directory with the mode m.
func mkDir(m fs.FileMode) func(t *testing.T, path string) {
	return func(t *testing.T, path string) {
		t.Helper()

		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}

		if err := os.Chmod(path, m); err != nil {
			t.Fatalf("chmod: %v", err)
		}
	}
}

// mkFile makes a regular file with mode 0700.
func mkFile(t *testing.T, path string) {
	t.Helper()

	if err := os.WriteFile(path, nil, 0o700); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// mkLink makes a link to a correct directory.
func mkLink(t *testing.T, path string) {
	t.Helper()

	target := path + "-target"
	mkDir(0o700)(t, target)

	if err := syscall.Symlink(target, path); err != nil {
		t.Fatalf("symlink: %v", err)
	}
}
