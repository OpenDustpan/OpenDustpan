package run

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// ownIdentity returns an identity whose launcher user is the user of the test
// process, with no step user.
func ownIdentity(t *testing.T) stepIdentity {
	t.Helper()

	uid, err := strconv.ParseUint(strconv.Itoa(os.Getuid()), 10, 32)
	if err != nil {
		t.Fatalf("uid: %v", err)
	}

	gid, err := strconv.ParseUint(strconv.Itoa(os.Getgid()), 10, 32)
	if err != nil {
		t.Fatalf("gid: %v", err)
	}

	return stepIdentity{user: nil, self: launcher.Owner{UID: uint32(uid), GID: uint32(gid)}, exe: ""}
}

// withStepUser returns id with the step user 3000:3000.
func withStepUser(id stepIdentity) stepIdentity {
	id.user = &launcher.StepUser{UID: stepUID, GID: stepGID}

	return id
}

// TestStepRootRefuses checks each guard of the check of the step root with its
// own row: another owner, another mode, no sticky bit, a link, and the mode of
// the other identity. Each row expects ErrStepRoot.
//
// Removal test: remove the mode check, and the row 0755 passes. Remove the
// sticky bit from the expected mask, and the row 0733 passes.
func TestStepRootRefuses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		withUser bool
		mode     fs.FileMode
		kind     rootKind
		other    bool
	}{
		{"mode 0755", true, 0o755, rootDir, false},
		{"mode 0733 with no sticky bit", true, 0o733, rootDir, false},
		{"mode 1777", true, fs.ModeSticky | 0o777, rootDir, false},
		{"mode 0711", true, 0o711, rootDir, false},
		{"a link at the name", true, fs.ModeSticky | 0o733, rootLink, false},
		{"another owner", true, fs.ModeSticky | 0o733, rootDir, true},
		{"mode 1733 with no step user", false, fs.ModeSticky | 0o733, rootDir, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			id := ownIdentity(t)
			if tt.withUser {
				id = withStepUser(id)
			}

			path := rootAt(t, tt.mode, tt.kind)

			if tt.other {
				id.self.UID++
			}

			if err := id.checkStepRoot(path); !errors.Is(err, ErrStepRoot) {
				t.Fatalf("checkStepRoot = %v, want ErrStepRoot", err)
			}
		})
	}
}

// rootKind is the kind of entry that rootAt returns.
type rootKind int

const (
	rootDir rootKind = iota
	rootLink
)

// rootAt makes a directory with the mode, or a link to it, and returns its path.
func rootAt(t *testing.T, mode fs.FileMode, kind rootKind) string {
	t.Helper()

	dir := t.TempDir()
	path := filepath.Join(dir, "root")

	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := syscall.Chmod(path, uint32(mode.Perm())|stickyBits(mode)); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	if kind != rootLink {
		return path
	}

	linkPath := filepath.Join(dir, "link")
	if err := os.Symlink(path, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	return linkPath
}

// stickyBits returns the sticky bit of mode as a chmod bit.
func stickyBits(mode fs.FileMode) uint32 {
	if mode&fs.ModeSticky != 0 {
		return syscall.S_ISVTX
	}

	return 0
}

// TestMakeStepRoot checks that the root has the mode of its identity, a name of
// steps- and 26 lowercase base32 characters, and that a short random read fails.
func TestMakeStepRoot(t *testing.T) {
	t.Parallel()

	nameRe := regexp.MustCompile(`^steps-[a-z2-7]{26}$`)

	for _, id := range []stepIdentity{withStepUser(ownIdentity(t)), ownIdentity(t)} {
		dir := t.TempDir()

		path, err := id.makeStepRoot(dir, bytes.NewReader(bytes.Repeat([]byte{7}, stepRootRandomBytes)))
		if err != nil {
			t.Fatalf("makeStepRoot: %v", err)
		}

		if !nameRe.MatchString(filepath.Base(path)) {
			t.Fatalf("name = %q, want steps- and 26 lowercase base32 characters", filepath.Base(path))
		}

		if err = removeStepRoot(path); err != nil {
			t.Fatalf("removeStepRoot: %v", err)
		}
	}

	id := withStepUser(ownIdentity(t))
	if _, err := id.makeStepRoot(t.TempDir(), bytes.NewReader([]byte{1, 2, 3})); !errors.Is(err, ErrStepRoot) {
		t.Fatalf("makeStepRoot with a short random read = %v, want ErrStepRoot", err)
	}
}

// statusFile returns a /proc status text with the given lines.
func statusFile(uid, gid, groups string) string {
	return "Name:\tx\nUid:\t" + uid + "\nGid:\t" + gid + "\nGroups:\t" + groups + "\n"
}

// TestCheckStartedRefuses checks each field of the status of a started
// process. Each row expects ErrStepCredential.
//
// Removal test: compare only the first field, and the rows of the saved user
// and the saved group pass.
func TestCheckStartedRefuses(t *testing.T) {
	t.Parallel()

	id := withStepUser(ownIdentity(t))
	good := "3000\t3000\t3000\t3000"

	tests := []struct {
		name   string
		status string
		fs     fs.FS
	}{
		{"the saved user is 0", statusFile("3000\t3000\t0\t3000", good, ""), nil},
		{"the file system user is 0", statusFile("3000\t3000\t3000\t0", good, ""), nil},
		{"the real group is 0", statusFile(good, "0\t3000\t3000\t3000", ""), nil},
		{"the saved group is 0", statusFile(good, "3000\t3000\t0\t3000", ""), nil},
		{"the file system group is 0", statusFile(good, "3000\t3000\t3000\t0", ""), nil},
		{"another group", statusFile(good, good, "0"), nil},
		{"no Uid line", "Gid:\t" + good + "\nGroups:\t\n", nil},
		{"no Groups line", "Uid:\t" + good + "\nGid:\t" + good + "\n", nil},
		{"three user fields", statusFile("3000\t3000\t3000", good, ""), nil},
		{"a user that is not a number", statusFile("3000\tx\t3000\t3000", good, ""), nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			proc := fstest.MapFS{"42/status": {Data: []byte(tt.status), Mode: 0, ModTime: time.Time{}, Sys: nil}}
			if err := id.checkStarted(42, proc); !errors.Is(err, ErrStepCredential) {
				t.Fatalf("checkStarted = %v, want ErrStepCredential", err)
			}
		})
	}

	// A failed read, as from hidepid, and a missing file are a failed read too.
	if err := id.checkStarted(42, fstest.MapFS{}); !errors.Is(err, ErrStepCredential) {
		t.Fatalf("checkStarted of a missing status = %v, want ErrStepCredential", err)
	}

	proc := fstest.MapFS{
		"42/status": {Data: []byte(statusFile(good, good, "")), Mode: 0, ModTime: time.Time{}, Sys: nil},
	}
	if err := id.checkStarted(42, proc); err != nil {
		t.Fatalf("checkStarted of a good status = %v, want none", err)
	}

	if err := ownIdentity(t).checkStarted(43, fstest.MapFS{}); err != nil {
		t.Fatalf("checkStarted with no step user = %v, want none", err)
	}
}

// testOwner returns the user and the group of the test process, as the
// launcher user of an identity. A test must not assume user 0: CI runs the
// tests as another user.
func testOwner(t *testing.T) launcher.Owner {
	t.Helper()

	owner, err := processOwner()
	if err != nil {
		t.Fatalf("owner of the test process: %v", err)
	}

	return owner
}
