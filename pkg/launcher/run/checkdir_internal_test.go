//go:build linux

package run

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// cdEntry makes one entry for a row of TestCheckDirRefuses in dir.
type cdEntry func(t *testing.T, dir, name string)

// cdDir returns an entry that is a directory with the mode m, owned by uid and
// gid. A negative uid or gid keeps the owner of the test process.
func cdDir(m fs.FileMode, uid, gid int) cdEntry {
	return func(t *testing.T, dir, name string) {
		t.Helper()

		path := filepath.Join(dir, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}

		if err := os.Chown(path, uid, gid); err != nil {
			t.Fatalf("chown: %v", err)
		}

		if err := syscall.Chmod(path, syscallMode(m)); err != nil {
			t.Fatalf("chmod: %v", err)
		}
	}
}

// cdFile is an entry that is a regular file with mode 0700.
func cdFile(t *testing.T, dir, name string) {
	t.Helper()

	path := filepath.Join(dir, name)

	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := syscall.Chmod(path, 0o700); err != nil {
		t.Fatalf("chmod: %v", err)
	}
}

// cdLink is an entry that is a link to a correct directory.
func cdLink(t *testing.T, dir, name string) {
	t.Helper()

	cdDir(0o700, -1, -1)(t, dir, name+"-target")

	if err := os.Symlink(filepath.Join(dir, name+"-target"), filepath.Join(dir, name)); err != nil {
		t.Fatalf("symlink: %v", err)
	}
}

// TestCheckDirRefuses sends one hostile entry at a time straight to checkDir,
// as if the mkdir and every other layer had passed it. Each row changes one
// field of a correct directory. The rows with another user or group need user
// 0 to make the owner.
//
// Removal test: remove one clause of the condition of checkDir, and its row
// passes.
func TestCheckDirRefuses(t *testing.T) {
	t.Parallel()

	own := testOwner(t)
	step := &launcher.StepUser{UID: idBUID, GID: idBGID}

	tests := []struct {
		name  string
		user  *launcher.StepUser
		root  bool
		entry cdEntry
		want  bool
	}{
		{"a correct directory", nil, false, cdDir(0o700, -1, -1), false},
		{"mode 0750", nil, false, cdDir(0o750, -1, -1), true},
		{"mode 0701", nil, false, cdDir(0o701, -1, -1), true},
		{"mode 0500", nil, false, cdDir(0o500, -1, -1), true},
		{"mode 0700 with setgid", nil, false, cdDir(0o700|fs.ModeSetgid, -1, -1), true},
		{"mode 0700 with sticky", nil, false, cdDir(0o700|fs.ModeSticky, -1, -1), true},
		{"mode 0700 with setuid", nil, false, cdDir(0o700|fs.ModeSetuid, -1, -1), true},
		{"a regular file", nil, false, cdFile, true},
		{"a link to a correct directory", nil, false, cdLink, true},
		{"another user", nil, true, cdDir(0o700, os.Getuid()+1, -1), true},
		{
			name:  "a correct directory of the step user",
			user:  step,
			root:  true,
			entry: cdDir(0o700, idBUID, idBGID),
			want:  false,
		},
		{
			name:  "another user of the step user",
			user:  step,
			root:  true,
			entry: cdDir(0o700, idBUID+1, idBGID),
			want:  true,
		},
		{
			name:  "another group of the step user",
			user:  step,
			root:  true,
			entry: cdDir(0o700, idBUID, idBGID+1),
			want:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if tt.root {
				idBNeedRoot(t)
			}

			var want error
			if tt.want {
				want = ErrStepOwner
			}

			cdRow(t, stepIdentity{user: tt.user, self: own, exe: ""}, tt.entry, want)
		})
	}
}

// cdRow makes the entry and gives it to checkDir of id. It expects the error
// want, or no error for nil.
func cdRow(t *testing.T, id stepIdentity, entry cdEntry, want error) {
	t.Helper()

	base := t.TempDir()
	entry(t, base, "entry")

	parent, err := os.OpenRoot(base)
	if err != nil {
		t.Fatalf("open the parent: %v", err)
	}

	t.Cleanup(func() { closeRoot(parent) })

	if err = id.checkDir(parent, "entry"); !errors.Is(err, want) || (want == nil && err != nil) {
		t.Fatalf("checkDir = %v, want %v", err, want)
	}
}

// syscallMode returns the permission and special bits of m as the number that
// chmod takes.
func syscallMode(m fs.FileMode) uint32 {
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
