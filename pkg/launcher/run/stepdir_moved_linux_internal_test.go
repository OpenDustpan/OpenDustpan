//go:build linux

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
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// movedCases are what a step does with its directory dir. The directory to is
// next to it.
func movedCases() map[string]func(dir, to string) error {
	return map[string]func(dir, to string) error{
		"moved": os.Rename,
		"moved out of the step root": func(dir, _ string) error {
			return os.Rename(dir, filepath.Join(filepath.Dir(filepath.Dir(dir)), "out"))
		},
		"moved, with a link in its place": func(dir, to string) error {
			return errors.Join(os.Rename(dir, to), os.Symlink(to, dir), os.Lchown(dir, stepUID, stepGID))
		},
		"moved, with a new directory in its place": func(dir, to string) error {
			return errors.Join(os.Rename(dir, to), os.Mkdir(dir, ownerMode), os.Chown(dir, stepUID, stepGID))
		},
		"its Pulumi home moved": func(dir, to string) error {
			return errors.Join(os.Mkdir(filepath.Join(dir, "pulumi-home"), ownerMode),
				os.Rename(filepath.Join(dir, "pulumi-home"), to))
		},
		"its credentials linked": func(dir, to string) error {
			return errors.Join(os.WriteFile(filepath.Join(dir, "key"), []byte("x"), ownerFileMode),
				os.Link(filepath.Join(dir, "key"), to))
		},
		"its Pulumi home moved, and the directory made again": func(dir, to string) error {
			return errors.Join(os.Mkdir(filepath.Join(dir, "pulumi-home"), ownerMode),
				os.Rename(filepath.Join(dir, "pulumi-home"), to), os.Remove(dir), os.Mkdir(dir, ownerMode),
				os.Chown(dir, stepUID, stepGID))
		},
	}
}

// TestEndStepDirRefusesAMovedDirectory proves that the removal of the directory
// of a step fails when the step moved it: the job token is in the moved
// directory, and the next step could read it.
//
// Removal test: remove the call of checkEmptyRoot or checkSameDir from
// removeStepDir.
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

	if err = os.RemoveAll(filepath.Join(r.stepRoot, "x")); err != nil {
		t.Fatalf("remove the entry: %v", err)
	}

	if err = errors.Join(r.beginStepDir(1), r.endStepDir(1)); err != nil {
		t.Fatalf("a step that moves nothing = %v, want nil", err)
	}
}

// TestCheckSameDir proves that the check refuses a missing directory, another
// directory, and a call with no directory to compare.
//
// Removal test: remove one condition of checkSameDir.
func TestCheckSameDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	t.Cleanup(func() { closeRoot(root) })

	if err = errors.Join(root.Mkdir("s-0", ownerMode), root.Mkdir("s-1", ownerMode)); err != nil {
		t.Fatalf("make the directories: %v", err)
	}

	made, err := root.Lstat("s-0")
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}

	if err = checkSameDir(root, "s-0", made); err != nil {
		t.Errorf("the same directory = %v, want nil", err)
	}

	for name, err := range map[string]error{
		"another directory":   checkSameDir(root, "s-1", made),
		"a missing directory": checkSameDir(root, "s-2", made),
		"no directory made":   checkSameDir(root, "s-0", nil),
	} {
		if !errors.Is(err, ErrStepDirRemove) {
			t.Errorf("%s = %v, want ErrStepDirRemove", name, err)
		}
	}
}

// TestLastStepDirRemovalFailsThePhase proves that a failed removal after the last
// step fails the phase.
//
// Removal test: ignore the error of endStepDir after the last step.
func TestLastStepDirRemovalFailsThePhase(t *testing.T) {
	t.Parallel()
	idBNeedRoot(t)

	step := stepOf()
	step.Name = "first"

	a := assignmentOf("", "")
	a.Steps = []protocol.Step{step}

	r := guardRun(t, newGuardTransport(), a)
	r.identity = stepIdentity{
		user: idBStepUser(),
		self: testOwner(t),
		exe:  idBNewChild(t, idBEPERM, idBPass, idBPass).exe,
	}
	r.stepRootDir = idBStepRoot(t)

	if err := r.store.Store("first", idBDone("first", 0, "")); err != nil {
		t.Fatalf("store the state: %v", err)
	}

	if fin := r.runSteps(t.Context()); fin.Succeeded || !r.sandboxFailed() {
		t.Fatalf("finish = %+v, sandbox failure %v; want a failed phase", fin, r.sandboxFailed())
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
