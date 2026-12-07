//go:build linux

package run

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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

		if err := os.Chmod(path, m); err != nil {
			t.Fatalf("chmod: %v", err)
		}
	}
}

// cdFile is an entry that is a regular file with mode 0700.
func cdFile(t *testing.T, dir, name string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(dir, name), nil, 0o700); err != nil {
		t.Fatalf("write: %v", err)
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
		{name: "a correct directory", entry: cdDir(0o700, -1, -1), want: false},
		{name: "mode 0750", entry: cdDir(0o750, -1, -1), want: true},
		{name: "mode 0701", entry: cdDir(0o701, -1, -1), want: true},
		{name: "mode 0500", entry: cdDir(0o500, -1, -1), want: true},
		{name: "mode 0700 with setgid", entry: cdDir(0o700|fs.ModeSetgid, -1, -1), want: true},
		{name: "mode 0700 with sticky", entry: cdDir(0o700|fs.ModeSticky, -1, -1), want: true},
		{name: "mode 0700 with setuid", entry: cdDir(0o700|fs.ModeSetuid, -1, -1), want: true},
		{name: "a regular file", entry: cdFile, want: true},
		{name: "a link to a correct directory", entry: cdLink, want: true},
		{name: "another user", root: true, entry: cdDir(0o700, os.Getuid()+1, -1), want: true},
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

			base := t.TempDir()
			tt.entry(t, base, "entry")

			parent, err := os.OpenRoot(base)
			if err != nil {
				t.Fatalf("open the parent: %v", err)
			}

			t.Cleanup(func() { closeRoot(parent) })

			id := stepIdentity{user: tt.user, self: own, exe: ""}

			err = id.checkDir(parent, "entry")
			if !tt.want {
				if err != nil {
					t.Fatalf("checkDir = %v, want no error", err)
				}

				return
			}

			if !errors.Is(err, ErrStepOwner) {
				t.Fatalf("checkDir = %v, want ErrStepOwner", err)
			}
		})
	}
}
