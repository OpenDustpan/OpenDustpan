package stepchild_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// TestStepChildChecksAnEntry checks that the operation check accepts what a
// write makes, and refuses each other type, mode and owner. The directory is
// the profile directory that tree makes.
//
// Removal test: remove one condition of checkEntry.
func TestStepChildChecksAnEntry(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		make func(path string) error
		euid int
		want int
	}{
		{"a file of a write", writeKey, os.Geteuid(), 0},
		{"another mode", func(p string) error { return errors.Join(writeKey(p), os.Chmod(p, 0o400)) }, os.Geteuid(), 1},
		{"another owner", writeKey, os.Geteuid() + 1, 1},
		{"a directory", func(p string) error { return os.Mkdir(p, 0o700) }, os.Geteuid(), 1},
		{"a FIFO", func(p string) error { return syscall.Mkfifo(p, 0o600) }, os.Geteuid(), 1},
		{"a link to a good file", func(p string) error {
			return errors.Join(writeKey(p+".real"), os.Symlink(filepath.Base(p)+".real", p))
		}, os.Geteuid(), 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sdir := filepath.Join(tree(t), "s-0")
			if err := tt.make(filepath.Join(sdir, "profile", "key")); err != nil {
				t.Fatalf("make: %v", err)
			}

			sys := new(fake).system()
			sys.Euid = func() int { return tt.euid }

			var errOut strings.Builder

			got := stepchild.Main([]string{"check", sdir, "profile", "key"}, &errOut, &stepchild.IO{
				Stdin: strings.NewReader(""), Stdout: &strings.Builder{}, Environ: nil, Sys: sys, Files: nil,
			})
			if got != tt.want {
				t.Fatalf("check = %d %s, want %d", got, errOut.String(), tt.want)
			}
		})
	}
}

func writeKey(path string) error {
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		return fmt.Errorf("write: %w", err)
	}

	return nil
}

// TestStepChildPluginCache checks the link of the Pulumi plugins to the home of
// the steps.
func TestStepChildPluginCache(t *testing.T) {
	t.Parallel()

	root := pulumiTree(t)
	sdir, home := filepath.Join(root, "s-0"), filepath.Join(root, "home")

	r := call(new(fake), nil, "", "plugins", sdir, home)
	target, err := os.Readlink(filepath.Join(sdir, "pulumi-home", "plugins"))

	if r.code != 0 || err != nil || target != filepath.Join(home, ".pulumi", "plugins") {
		t.Fatalf("plugins = %d %s, link %q, %v", r.code, r.stderr, target, err)
	}
}

// TestStepChildPluginCacheRefusesALink checks that a link in the place of the
// cache is refused.
//
// Removal test: remove one call of ensureDir from LinkPluginCache.
func TestStepChildPluginCacheRefusesALink(t *testing.T) {
	t.Parallel()

	for _, planted := range []string{".pulumi", ".pulumi/plugins"} {
		t.Run(planted, func(t *testing.T) {
			t.Parallel()

			root := pulumiTree(t)
			sdir, home := filepath.Join(root, "s-0"), filepath.Join(root, "home")
			path := filepath.Join(home, planted)

			err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.Symlink(t.TempDir(), path))
			if err != nil {
				t.Fatalf("plant: %v", err)
			}

			r := call(new(fake), nil, "", "plugins", sdir, home)
			if r.code != 1 || !strings.Contains(r.stderr, stepchild.ErrPluginDir.Error()) {
				t.Fatalf("plugins = %d %s, want ErrPluginDir", r.code, r.stderr)
			}
		})
	}
}

// pulumiTree makes a step directory with a Pulumi home directory, and the home
// of the steps. It returns the directory of both.
func pulumiTree(t *testing.T) string {
	t.Helper()

	root := tree(t)
	sdir, home := filepath.Join(root, "s-0"), filepath.Join(root, "home")

	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if r := call(new(fake), nil, "", "mkdir", sdir, "pulumi-home"); r.code != 0 {
		t.Fatalf("mkdir: %s", r.stderr)
	}

	return root
}
