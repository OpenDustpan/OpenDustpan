package stepchild_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

const planText = "the plan"

// planSum returns the SHA-256 of planText.
func planSum() string {
	h := sha256.Sum256([]byte(planText))

	return hex.EncodeToString(h[:])
}

// planTree makes a checkout with a file, a directory, a FIFO, a link to a file
// out of it, a link to a file in it, and links to directories. The directory
// outside is next to it and holds the file secret.
func planTree(t *testing.T) string {
	t.Helper()

	base := t.TempDir()
	checkout, outside := filepath.Join(base, "checkout"), filepath.Join(base, "outside")

	err := errors.Join(
		os.Mkdir(checkout, 0o700), os.Mkdir(outside, 0o700), os.Mkdir(filepath.Join(checkout, "dir"), 0o700),
		os.WriteFile(filepath.Join(outside, "secret"), []byte("secret"), 0o600),
		os.WriteFile(filepath.Join(checkout, "file"), []byte(planText), 0o600),
		os.WriteFile(filepath.Join(checkout, "dir", "file"), []byte(planText), 0o600),
		os.Symlink(filepath.Join(outside, "secret"), filepath.Join(checkout, "link-out")),
		os.Symlink("file", filepath.Join(checkout, "link-in")),
		os.Symlink(filepath.Join(outside, "new"), filepath.Join(checkout, "link-new")),
		os.Symlink(outside, filepath.Join(checkout, "dir-out")),
		os.Symlink("dir", filepath.Join(checkout, "dir-in")),
		syscall.Mkfifo(filepath.Join(checkout, "fifo"), 0o600),
	)
	if err != nil {
		t.Fatalf("make the tree: %v", err)
	}

	return checkout
}

// assertBadArgs checks that the child refuses args and changes nothing, and
// that the check of the argument list refused them, not a later layer.
func assertBadArgs(t *testing.T, checkout string, args []string) {
	t.Helper()

	assertRefused(t, checkout, nil, planText, args)

	if r := call(new(fake), nil, planText, args...); !strings.Contains(r.stderr, stepchild.ErrArgs.Error()) {
		t.Errorf("%q = %q, want a refusal of the arguments", args, r.stderr)
	}
}

// hostilePaths are paths that no plan operation accepts.
func hostilePaths() []string {
	return []string{
		"", ".", "..", "../outside/secret", "dir/../../outside/secret", "/etc/passwd", "dir//file", "./file", "dir/",
		"dir/../file", "a\nb", "a\rb", "a\x00b", "a\x7fb", `a\b`, strings.Repeat("a", stepchild.MaxPlanPath+1),
	}
}

// TestPlanFilesRefuseAHostilePath checks the path check of the child and the
// one of each file function alone.
func TestPlanFilesRefuseAHostilePath(t *testing.T) {
	t.Parallel()

	checkout := planTree(t)

	for _, path := range hostilePaths() {
		assertBadArgs(t, checkout, stepchild.ReadPlanArgs(checkout, path))
		assertBadArgs(t, checkout, stepchild.WritePlanArgs(checkout, path, planSum()))

		if err := stepchild.ReadPlanFile(checkout, path, new(bytes.Buffer)); !errors.Is(err, stepchild.ErrPlanPath) {
			t.Errorf("ReadPlanFile(%q) = %v, want ErrPlanPath", path, err)
		}

		err := stepchild.WritePlanFile(checkout, path, planSum(), strings.NewReader(planText))
		if !errors.Is(err, stepchild.ErrPlanPath) {
			t.Errorf("WritePlanFile(%q) = %v, want ErrPlanPath", path, err)
		}
	}
}

// TestPlanOperationsRefuseHostileArguments checks the argument list of the
// plan operations.
func TestPlanOperationsRefuseHostileArguments(t *testing.T) {
	t.Parallel()

	checkout := planTree(t)
	sum := planSum()

	for name, args := range map[string][]string{
		"read with no path":            {"plan-read", checkout},
		"read with one more argument":  {"plan-read", checkout, "file", "file"},
		"read of another directory":    {"plan-read", filepath.Join(filepath.Dir(checkout), "outside"), "secret"},
		"read of a relative checkout":  {"plan-read", "checkout", "file"},
		"read of an unclean checkout":  {"plan-read", checkout + "/../checkout", "file"},
		"write with no hash":           {"plan-write", checkout, "new"},
		"write with one more argument": {"plan-write", checkout, "new", sum, sum},
		"write to another directory":   {"plan-write", filepath.Join(filepath.Dir(checkout), "outside"), "new", sum},
		"write with a short hash":      {"plan-write", checkout, "new", "abcd"},
		"write with an upper case hash": {
			"plan-write", checkout, "new", strings.ToUpper(sum),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assertBadArgs(t, checkout, args)

			// The directory next to the checkout never changes.
			left, err := os.ReadDir(filepath.Join(filepath.Dir(checkout), "outside"))
			if err != nil || len(left) != 1 {
				t.Fatalf("outside = %v, %v, want the file secret only", left, err)
			}
		})
	}
}

// TestReadPlanFile checks the file that a read accepts and each entry that it
// refuses. A FIFO never blocks the read.
func TestReadPlanFile(t *testing.T) {
	t.Parallel()

	checkout := planTree(t)

	for path, want := range map[string]error{
		"file": nil, "dir/file": nil,
		"none": stepchild.ErrPlanMissing, "none/file": stepchild.ErrPlanMissing,
		"link-out": stepchild.ErrPlanFile, "link-in": stepchild.ErrPlanFile, "link-new": stepchild.ErrPlanFile,
		"fifo": stepchild.ErrPlanFile, "dir": stepchild.ErrPlanFile,
		"dir-out/secret": stepchild.ErrPlanPath, "dir-in/file": stepchild.ErrPlanPath, "file/x": stepchild.ErrPlanPath,
	} {
		r := call(new(fake), nil, "", stepchild.ReadPlanArgs(checkout, path)...)

		if want == nil {
			if r.code != 0 || r.out != planText {
				t.Errorf("read %s = %+v, want the plan", path, r)
			}

			continue
		}

		if r.code != 1 || r.out != "" || !strings.Contains(r.stderr, want.Error()) {
			t.Errorf("read %s = %+v, want %q", path, r, want)
		}
	}
}

// TestWritePlanFile checks the mode of a new plan file and of its directories,
// and that a refused write leaves no file.
func TestWritePlanFile(t *testing.T) {
	t.Parallel()

	checkout := planTree(t)
	write := func(path, content string) result {
		return call(new(fake), nil, content, stepchild.WritePlanArgs(checkout, path, planSum())...)
	}

	if r := write("new/deep/tfplan", planText); r.code != 0 || r.out != "" {
		t.Fatalf("write = %+v, want success", r)
	}

	for name, mode := range map[string]os.FileMode{
		"new": os.ModeDir | 0o700, "new/deep": os.ModeDir | 0o700, "new/deep/tfplan": 0o600,
	} {
		if info, err := os.Lstat(filepath.Join(checkout, name)); err != nil || info.Mode() != mode {
			t.Fatalf("%s = %v, %v, want mode %v", name, info, err, mode)
		}
	}

	for _, tc := range []struct {
		path, content string
		want          error
	}{
		{"other", "another plan", stepchild.ErrPlanContent},
		{"other", "", stepchild.ErrPlanContent},
		{"file", planText, stepchild.ErrPlanExists},
		{"dir", planText, stepchild.ErrPlanExists},
		{"fifo", planText, stepchild.ErrPlanExists},
		{"link-in", planText, stepchild.ErrPlanExists},
		{"link-new", planText, stepchild.ErrPlanExists},
		{"dir-out/new", planText, stepchild.ErrPlanPath},
		{"dir-in/new", planText, stepchild.ErrPlanPath},
		{"file/new", planText, stepchild.ErrPlanPath},
	} {
		before := entries(t, filepath.Dir(checkout))

		if r := write(tc.path, tc.content); r.code != 1 || !strings.Contains(r.stderr, tc.want.Error()) {
			t.Errorf("write %s = %+v, want %q", tc.path, r, tc.want)
		}

		if after := entries(t, filepath.Dir(checkout)); after != before {
			t.Errorf("write %s changed the tree:\nbefore:\n%s\nafter:\n%s", tc.path, before, after)
		}
	}
}

// TestRunLimit checks that only a plan operation gets the longer time.
func TestRunLimit(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{nil, {"mkdir"}, {"write", "plan-read"}} {
		if got := stepchild.RunLimit(args); got != stepchild.MaxRun {
			t.Errorf("RunLimit(%q) = %v, want %v", args, got, stepchild.MaxRun)
		}
	}

	for _, op := range []string{"plan-read", "plan-write"} {
		if got := stepchild.RunLimit([]string{op}); got != stepchild.MaxPlanRun {
			t.Errorf("RunLimit(%s) = %v, want %v", op, got, stepchild.MaxPlanRun)
		}
	}
}
