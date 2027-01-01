package stepchild

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestParseRefusesOneBadArgument sends lists with one bad argument each to
// parse, so that no missing file can hide a removed check.
//
// Removal test: remove one condition of parseCheck, parsePluginCache or
// writeTarget.
func TestParseRefusesOneBadArgument(t *testing.T) {
	t.Parallel()

	const sdir, home = "/steps/s-0", "/steps/home"

	for name, args := range map[string][]string{
		"check with a relative directory":        {"check", "steps/s-0", "profile"},
		"check with an unclean directory":        {"check", "/steps/../steps/s-0", "profile"},
		"check outside a step directory":         {"check", "/steps", "profile"},
		"check of another directory":             {"check", sdir, "home"},
		"check of a file that a write refuses":   {"check", sdir, "pulumi-home", "config.json"},
		"plugins with a relative directory":      {"plugins", "steps/s-0", home},
		"plugins outside a step directory":       {"plugins", "/steps", home},
		"plugins with an unclean home":           {"plugins", sdir, "/steps/../steps/home"},
		"plugins with another home":              {"plugins", sdir, "/steps/tmp"},
		"write of another file in the CLI home":  {"write", sdir, "pulumi-home", "config.json"},
		"write of the credentials in the parent": {"write", sdir, ".", "credentials.json"},
		"write of other values in the parent":    {"write", sdir, ".", "other.tfvars.json"},
		"write of the values in the CLI home":    {"write", sdir, "pulumi-home", "profile.tfvars.json"},
	} {
		if _, err := parse(args); !errors.Is(err, ErrArgs) {
			t.Errorf("%s: parse = %v, want ErrArgs", name, err)
		}
	}

	for _, args := range [][]string{
		{"check", sdir, "profile"},
		{"check", sdir, "pulumi-home", "credentials.json"},
		{"plugins", sdir, home},
		{"link", home},
		{"write", sdir, "pulumi-home", "credentials.json"},
		{"write", sdir, ".", "profile.tfvars.json"},
		{"check", sdir, ".", "profile.tfvars.json"},
	} {
		if _, err := parse(args); err != nil {
			t.Errorf("parse(%q) = %v, want nil", args, err)
		}
	}
}

// TestOpenOwnedRefusesALink checks that a directory that a step moved and
// replaced with a link is refused, and a directory of another user.
//
// Removal test: open the directory with openRoot, or remove the check of
// os.SameFile from openSame.
func TestOpenOwnedRefusesALink(t *testing.T) {
	t.Parallel()

	dir, link := t.TempDir(), filepath.Join(t.TempDir(), "s-0")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	for name, call := range map[string]func() error{
		"home of the helper":  func() error { return LinkHelper(link, testProgram(t)) },
		"home of the plugins": func() error { return LinkPluginCache(dir, link) },
		"another directory": func() error {
			info, err := os.Stat(t.TempDir())
			if err != nil {
				t.Fatalf("stat: %v", err)
			}

			_, err = openSame(dir, info)

			return err
		},
		"open":         func() error { _, err := openOwned(link, os.Geteuid()); return err },
		"another user": func() error { _, err := openOwned(dir, os.Geteuid()+1); return err },
	} {
		if err := call(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}

	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Fatalf("the directory behind the link = %v, %v, want it empty", left, err)
	}

	root, err := openOwned(dir, os.Geteuid())
	if err != nil {
		t.Fatalf("openOwned = %v, want nil", err)
	}

	if err = root.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func testProgram(t *testing.T) string {
	t.Helper()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}

	return exe
}

// TestCheckNotOpenRefusesAMissingProgram checks that a path that the check
// cannot read is refused.
func TestCheckNotOpenRefusesAMissingProgram(t *testing.T) {
	t.Parallel()

	if err := checkNotOpen(filepath.Join(t.TempDir(), "gone"), -1); !errors.Is(err, ErrHelperProgram) {
		t.Fatalf("checkNotOpen = %v, want ErrHelperProgram", err)
	}
}

// TestReplaceable is the table of the entries that a user can replace.
//
// Removal test: remove one condition of replaceable.
func TestReplaceable(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := filepath.Join(dir, "file")

	err := errors.Join(
		os.WriteFile(file, nil, 0o600), os.Chmod(file, os.ModeSticky|0o600), os.Chmod(dir, os.ModeSticky|0o700),
	)
	if err != nil {
		t.Fatalf("make the entries: %v", err)
	}

	other := os.Geteuid() + 1

	for name, tt := range map[string]struct {
		path     string
		uid      int
		writable bool
		want     bool
	}{
		"own entry":                    {file, os.Geteuid(), false, true},
		"entry of another user":        {file, other, false, false},
		"writable file":                {file, other, true, true},
		"writable directory, sticky":   {dir, other, true, false},
		"writable directory, no bit":   {filepath.Dir(dir), other, true, true},
		"directory with no permission": {filepath.Dir(dir), other, false, false},
	} {
		info, err := os.Stat(tt.path)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}

		if got := replaceable(info, tt.uid, tt.writable); got != tt.want {
			t.Errorf("%s: replaceable = %t, want %t", name, got, tt.want)
		}
	}
}

// TestOpenLockedRefusesALink checks that the unlock of a directory does not
// follow a link and changes no mode behind it.
//
// Removal test: remove the check of the type from openLocked.
func TestOpenLockedRefusesALink(t *testing.T) {
	t.Parallel()

	const mode = 0o500

	dir, link := t.TempDir(), filepath.Join(t.TempDir(), "s-0")
	if err := errors.Join(os.Chmod(dir, mode), os.Symlink(dir, link)); err != nil {
		t.Fatalf("prepare: %v", err)
	}

	if _, err := openLocked(link); !errors.Is(err, ErrNotDirectory) {
		t.Errorf("openLocked = %v, want ErrNotDirectory", err)
	}

	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != mode {
		t.Errorf("the directory behind the link = %v, %v, want the mode %o", info, err, mode)
	}
}
