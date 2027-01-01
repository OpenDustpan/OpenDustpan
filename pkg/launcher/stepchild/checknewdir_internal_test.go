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
		{"a correct directory", mkDir(0o700), 0, false, false},
		{"another user", mkDir(0o700), 1, true, true},
		{"mode 0750", mkDir(0o750), 0, true, true},
		{"mode 0701", mkDir(0o701), 0, true, true},
		{"mode 0500", mkDir(0o500), 0, true, true},
		{"the setuid bit", mkDir(0o700 | fs.ModeSetuid), 0, true, true},
		{"the setgid bit", mkDir(0o700 | fs.ModeSetgid), 0, true, true},
		{"the sticky bit", mkDir(0o700 | fs.ModeSticky), 0, true, true},
		{"a regular file", mkFile, 0, false, true},
		{"a link to a correct directory", mkLink, 0, false, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "entry")
			tt.make(t, path)

			in := &IO{Files: nil, Stdin: nil, Stdout: nil, Environ: nil, Sys: System{
				Harden: nil, Umask: nil, Kill: nil, File: nil, Euid: func() int { return os.Geteuid() + tt.euidShift },
			}}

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

		if err := syscall.Chmod(path, chmodBits(m)); err != nil {
			t.Fatalf("chmod: %v", err)
		}
	}
}

// mkFile makes a regular file with mode 0700.
func mkFile(t *testing.T, path string) {
	t.Helper()

	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := syscall.Chmod(path, 0o700); err != nil {
		t.Fatalf("chmod: %v", err)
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

// chmodBits returns the permission and special bits of m as the number that
// chmod takes.
func chmodBits(m fs.FileMode) uint32 {
	mode := uint32(m.Perm())

	if m&fs.ModeSetuid != 0 {
		mode |= syscall.S_ISUID
	}

	if m&fs.ModeSetgid != 0 {
		mode |= syscall.S_ISGID
	}

	if m&fs.ModeSticky != 0 {
		mode |= syscall.S_ISVTX
	}

	return mode
}
