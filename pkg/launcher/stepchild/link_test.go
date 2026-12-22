package stepchild_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// plugins is the plugin directory of OpenTofu in the home.
const plugins = ".terraform.d/plugins"

// program returns the path of the test binary: a program that the test can run.
func program(t *testing.T) string {
	t.Helper()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}

	return exe
}

// put makes the entry path in home: a directory for "dir", a link to target
// for "link", and an executable file for "file".
func put(t *testing.T, home, path, kind, target string) {
	t.Helper()

	full := filepath.Join(home, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	var err error

	switch kind {
	case "dir":
		err = os.MkdirAll(full, 0o700)
	case "link":
		err = os.Symlink(target, full)
	default:
		err = os.WriteFile(full, []byte("#!/bin/sh\n"), 0o600)
	}

	if err != nil {
		t.Fatalf("make %s: %v", path, err)
	}
}

// TestLinkHelper checks the link in an empty home, a second call, and a home
// with other plugins that OpenTofu does not start as the helper.
func TestLinkHelper(t *testing.T) {
	t.Parallel()

	if stepchild.HelperLink != launcher.HelperOpenTofu {
		t.Fatalf("HelperLink = %q, want %q", stepchild.HelperLink, launcher.HelperOpenTofu)
	}

	exe := program(t)
	home := t.TempDir()

	put(t, home, plugins+"/linux_amd64/terraform-provider-x", "file", "")
	put(t, home, plugins+"/terraform-credentials-other", "file", "")
	put(t, home, plugins+"/registry.opentofu.org/a/b", "dir", "")

	for range 2 {
		if err := stepchild.LinkHelper(home, exe); err != nil {
			t.Fatalf("LinkHelper: %v", err)
		}
	}

	if got, err := os.Readlink(filepath.Join(home, plugins, stepchild.HelperLink)); err != nil || got != exe {
		t.Fatalf("link = %q, %v, want %q", got, err, exe)
	}
}

// TestLinkHelperRefusesAPlantedHelper is the table of the entries that an
// earlier step can leave so that OpenTofu starts another program with the
// socket of the tool step. Each is refused, and stays as it is.
//
// Removal test: remove the case isHelperName in scanPlugins, the call of
// scanPlatform, or the check of the directory in ensureDir.
func TestLinkHelperRefusesAPlantedHelper(t *testing.T) {
	t.Parallel()

	outside := t.TempDir()

	tests := []struct {
		name, path, kind, target string
		want                     error
	}{
		{"a file at the name", plugins + "/" + stepchild.HelperLink, "file", "", stepchild.ErrPlanted},
		{"a link to another program", plugins + "/" + stepchild.HelperLink, "link", "/bin/sh", stepchild.ErrPlanted},
		{"a directory at the name", plugins + "/" + stepchild.HelperLink, "dir", "", stepchild.ErrPlanted},
		{"a version in the name", plugins + "/" + stepchild.HelperLink + "_v9.9.9", "file", "", stepchild.ErrPlanted},
		{"an exe suffix", plugins + "/" + stepchild.HelperLink + ".exe", "file", "", stepchild.ErrPlanted},
		{"upper case", plugins + "/Terraform-Credentials-Dustpan", "file", "", stepchild.ErrPlanted},
		{
			"in the directory of the platform", plugins + "/linux_amd64/" + stepchild.HelperLink + "_v1.0.0",
			"file", "", stepchild.ErrPlanted,
		},
		{
			"in the directory of another platform", plugins + "/linux_arm64/" + stepchild.HelperLink,
			"file", "", stepchild.ErrPlanted,
		},
		{"a link as the platform directory", plugins + "/linux_amd64", "link", outside, stepchild.ErrPluginDir},
		{"a link as the plugin directory", plugins, "link", outside, stepchild.ErrPluginDir},
		{"a link as the configuration directory", ".terraform.d", "link", outside, stepchild.ErrPluginDir},
		{"a file as the configuration directory", ".terraform.d", "file", "", stepchild.ErrPluginDir},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			home := t.TempDir()
			put(t, home, tt.path, tt.kind, tt.target)
			before := entries(t, filepath.Join(home, tt.path))

			if err := stepchild.LinkHelper(home, program(t)); !errors.Is(err, tt.want) {
				t.Fatalf("LinkHelper = %v, want %v", err, tt.want)
			}

			if after := entries(t, filepath.Join(home, tt.path)); after != before {
				t.Fatalf("the entry changed from %q to %q", before, after)
			}
		})
	}

	if left, err := os.ReadDir(outside); err != nil || len(left) != 0 {
		t.Fatalf("the directory behind the links = %v, %v, want it empty", left, err)
	}
}

// TestLinkHelperRefusesTheProgram checks that a program that the step user
// cannot run is refused before the home changes. OpenTofu gives no error for a
// helper that it cannot start.
//
// Removal test: remove the call of checkProgram from LinkHelper.
func TestLinkHelperRefusesTheProgram(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	for name, exe := range map[string]string{
		"no execute permission": plain, "missing": filepath.Join(dir, "gone"), "a directory": dir,
		"relative": "launcher", "empty": "", "unclean": filepath.Dir(program(t)) + "/./" + filepath.Base(program(t)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			home := t.TempDir()
			if err := stepchild.LinkHelper(home, exe); !errors.Is(err, stepchild.ErrHelperProgram) {
				t.Fatalf("LinkHelper = %v, want ErrHelperProgram", err)
			}

			if left, err := os.ReadDir(home); err != nil || len(left) != 0 {
				t.Fatalf("home = %v, %v, want it empty", left, err)
			}
		})
	}
}

// TestLinkHelperRefusesALaterPlant checks the home of a second tool step: the
// link is there, and a step in between left a program with a version, which
// sorts after the link.
//
// Removal test: return from scanPlugins when it finds the link.
func TestLinkHelperRefusesALaterPlant(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		plugins + "/" + stepchild.HelperLink + "_v9.9.9", plugins + "/zz_amd64/" + stepchild.HelperLink,
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			home := t.TempDir()
			if err := stepchild.LinkHelper(home, program(t)); err != nil {
				t.Fatalf("first LinkHelper: %v", err)
			}

			put(t, home, path, "file", "")

			if err := stepchild.LinkHelper(home, program(t)); !errors.Is(err, stepchild.ErrPlanted) {
				t.Fatalf("second LinkHelper = %v, want ErrPlanted", err)
			}
		})
	}
}

// TestLinkHelperMakesPrivateDirectories checks the mode of the directories that
// the link needs, with no help from the umask of the child.
func TestLinkHelperMakesPrivateDirectories(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	if err := stepchild.LinkHelper(home, program(t)); err != nil {
		t.Fatalf("LinkHelper: %v", err)
	}

	for _, dir := range []string{".terraform.d", plugins} {
		info, err := os.Lstat(filepath.Join(home, dir))
		if err != nil || info.Mode() != os.ModeDir|0o700 {
			t.Errorf("%s = %v, %v, want a directory with mode 0700", dir, info, err)
		}
	}
}
