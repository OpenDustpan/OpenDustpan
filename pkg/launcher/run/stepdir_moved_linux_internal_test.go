package run

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// movedCases are what a step does with its directory dir. The directory to is
// next to it.
func movedCases() map[string]func(dir, to string) error {
	return map[string]func(dir, to string) error{
		"moved": os.Rename,
		"moved, with a link in its place": func(dir, to string) error {
			return errors.Join(os.Rename(dir, to), os.Symlink(to, dir), os.Lchown(dir, stepUID, stepGID))
		},
		"moved, with a new directory in its place": func(dir, to string) error {
			return errors.Join(os.Rename(dir, to), os.Mkdir(dir, ownerMode), os.Chown(dir, stepUID, stepGID))
		},
	}
}

// TestEndStepDirRefusesAMovedDirectory proves that the removal of the directory
// of a step fails when the step moved it: the job token is in the moved
// directory, and the next step could read it.
//
// Removal test: remove the call of checkSameDir from endStepDir.
func TestEndStepDirRefusesAMovedDirectory(t *testing.T) {
	t.Parallel()

	for name, move := range movedCases() {
		t.Run(name+", with a step user", func(t *testing.T) {
			t.Parallel()

			moveStepDir(t, newChildEnv(t), move)
		})
		t.Run(name+", with no step user", func(t *testing.T) {
			t.Parallel()

			e := newChildEnv(t)
			e.id.user = nil
			moveStepDir(t, e, move)
		})
	}
}

// moveStepDir moves the directory of the first step of a phase, checks that its
// removal fails, and checks the removal for a second step that moves nothing.
func moveStepDir(t *testing.T, e childEnv, move func(dir, to string) error) {
	t.Helper()

	root, err := os.OpenRoot(e.stepRoot)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	t.Cleanup(func() { closeRoot(root) })

	r := new(phaseRun)
	r.identity, r.stepRoot, r.stepRootDir = e.id, e.stepRoot, root

	err = errors.Join(r.beginStepDir(0), move(filepath.Join(r.stepRoot, "s-0"), filepath.Join(r.stepRoot, "x")))
	if err != nil {
		t.Fatalf("begin and move: %v", err)
	}

	if err = r.endStepDir(0); !errors.Is(err, ErrStepDirRemove) {
		t.Fatalf("endStepDir = %v, want ErrStepDirRemove", err)
	}

	if _, err = root.Lstat("s-0"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the entry in the place of the directory = %v, want it gone", err)
	}

	if err = errors.Join(r.beginStepDir(1), r.endStepDir(1)); err != nil {
		t.Fatalf("a step that moves nothing = %v, want nil", err)
	}
}

// TestPulumiFilesChecksTheCredentials proves that a second child checks the
// credentials file of Pulumi. The fake child refuses that check only.
//
// Removal test: remove the call of checkStepFile from pulumiFiles.
func TestPulumiFilesChecksTheCredentials(t *testing.T) {
	t.Parallel()
	idBNeedRoot(t)

	c := idBNewChild(t, idBPass, idBPass, idBPass)
	script := `#!/bin/sh
case "$1 $4" in
"check credentials.json") echo "refused by the test" >&2; exit 1;;
esac
exit 0
`

	// A new file has no open write descriptor of the first one.
	c.exe = filepath.Join(filepath.Dir(c.exe), "checker")
	if err := errors.Join(os.WriteFile(c.exe, []byte(script), 0o600), syscall.Chmod(c.exe, 0o755)); err != nil {
		t.Fatalf("write the child: %v", err)
	}

	c.probe(t)

	id := stepIdentity{user: idBStepUser(), self: testOwner(t), exe: c.exe}

	_, err := id.pulumiFiles("/steps/s-0", "/steps/home", "https://dustpan.example", "job-token")
	if !errors.Is(err, ErrStepOwner) || !strings.Contains(err.Error(), "check "+launcher.FilePulumiCredentials) {
		t.Fatalf("pulumiFiles = %v, want the refusal of the check of the credentials file", err)
	}
}

// lockedVar tells the test binary that it runs as the user of the steps.
const lockedVar = "RUN_TEST_LOCKED_DIRECTORY"

// TestRemovesLockedDirectoriesWithNoStepUser proves that a launcher with no
// separate step user removes directories that a step locked. The permissions of
// a directory do not stop user 0, so the test runs as another user.
//
// Removal test: use the RemoveAll of os.Root in stepIdentity.remove.
func TestRemovesLockedDirectoriesWithNoStepUser(t *testing.T) {
	t.Parallel()

	if os.Geteuid() != 0 {
		removeLocked(t)

		return
	}

	if os.Getenv(lockedVar) != "" {
		t.Fatal("the test runs as user 0")
	}

	e := newChildEnv(t)

	dir := filepath.Join(e.base, "work")
	if err := errors.Join(os.Mkdir(dir, 0o700), os.Chown(dir, stepUID, stepGID)); err != nil {
		t.Fatalf("make the directory: %v", err)
	}

	attr := sysProcAttr()
	attr.Credential = e.id.credential()

	cmd := &exec.Cmd{
		Path: e.id.exe,
		Args: []string{
			e.id.exe, "-test.run=^TestRemovesLockedDirectoriesWithNoStepUser$", "-test.v", "-test.timeout=1m",
		},
		Env: []string{lockedVar + "=1", "TMPDIR=" + dir}, Dir: dir,
		Stdin: nil, Stdout: nil, Stderr: nil, ExtraFiles: nil, SysProcAttr: attr, Process: nil, ProcessState: nil,
		Err: nil, Cancel: nil, WaitDelay: 0,
	}

	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestRemovesLockedDirectoriesWithNoStepUser") {
		t.Fatalf("as the user of the steps: %v\n%s", err, out)
	}
}

func removeLocked(t *testing.T) {
	t.Helper()

	id := stepIdentity{user: nil, self: testOwner(t), exe: ""}

	for _, mode := range []uint32{0o500, 0} {
		dir := t.TempDir()
		locked := filepath.Join(dir, "s-0", "pulumi-home")

		err := errors.Join(os.MkdirAll(locked, 0o700),
			os.WriteFile(filepath.Join(locked, "credentials.json"), []byte("x"), 0o600), syscall.Chmod(locked, mode))
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}

		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatalf("open root: %v", err)
		}

		t.Cleanup(func() { closeRoot(root) })

		if err = id.remove(root, "s-0"); err != nil {
			t.Errorf("remove with the mode %o = %v, want nil", mode, err)
		}

		if _, err = root.Lstat("s-0"); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("s-0 with the mode %o = %v, want it gone", mode, err)
		}
	}
}
