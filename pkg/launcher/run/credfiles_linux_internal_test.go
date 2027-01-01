//go:build linux

package run

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

func TestCredentialFilesModeAndOwnerAsStepUser(t *testing.T) {
	t.Parallel()

	t.Run("the child writes 0600 as the step user", cfChildWritesAsStepUser)
	t.Run("a child that leaves a wide mode is refused", cfWideChildRefused)
}

// cfTool returns the absolute path of a system tool, for the fake child.
func cfTool(t *testing.T, name string) string {
	t.Helper()

	path, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("the tool %s is missing: %v", name, err)
	}

	return path
}

// cfFakeChild writes a shell script that stands for the step child. It appends
// its user and group to rec, and it does the operations mkdir, write and check in
// the same way as the child. The script has no environment: it uses absolute paths.
func cfFakeChild(t *testing.T, dir, rec string) string {
	t.Helper()

	return cfFakeChildUmask(t, dir, rec, "077")
}

// cfFakeChildUmask is cfFakeChild with the umask of the child set to mask. A
// wide mask makes a child that leaves a file with a mode over 0600.
func cfFakeChildUmask(t *testing.T, dir, rec, mask string) string {
	t.Helper()

	script := fmt.Sprintf(`#!/bin/sh
umask %[5]s
{ %[1]s -u; %[1]s -g; } >> "%[2]s"
case "$1" in
mkdir) %[3]s -m 700 "$2/$3" ;;
write) %[4]s > "$2/$3/$4" ;;
check)
	want=700
	[ -z "$4" ] || want=600
	[ "$(%[6]s -c %%a:%%u "$2/$3/$4")" = "$want:$(%[1]s -u)" ] ;;
*) exit 2 ;;
esac
`, cfTool(t, "id"), rec, cfTool(t, "mkdir"), cfTool(t, "cat"), mask, cfTool(t, "stat"))

	path := filepath.Join(dir, "fake-child")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatalf("write the fake child: %v", err)
	}

	// The step user runs the script, so it needs the execute bit for others.
	if err := syscall.Chmod(path, 0o755); err != nil {
		t.Fatalf("chmod the fake child: %v", err)
	}

	return path
}

// cfWideChildRefused runs a fake child with a wide umask, so that its file has
// a mode over 0600, and checks that writeProfileFiles and writeProfileValues
// refuse the result after the write.
func cfWideChildRefused(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)

	id := e.id
	id.exe = cfFakeChildUmask(t, e.base, filepath.Join(e.stepRoot, "creds"), "000")

	root, err := os.OpenRoot(e.stepRoot)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	t.Cleanup(func() { closeRoot(root) })

	if err = id.mkdir(root, "s-0"); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	files := []protocol.CredentialFile{cfFile("key.json", "KUBECONFIG", []byte("secret"))}

	got, err := writeProfileFiles(files, id, filepath.Join(e.stepRoot, "s-0"))
	if !errors.Is(err, ErrStepOwner) || got != nil {
		t.Fatalf("writeProfileFiles = %v, %v, want no lines and ErrStepOwner", got, err)
	}

	path, err := id.writeProfileValues(filepath.Join(e.stepRoot, "s-0"), []byte(`{"a":1}`))
	if !errors.Is(err, ErrStepOwner) || path != "" {
		t.Fatalf("writeProfileValues = %q, %v, want no path and ErrStepOwner", path, err)
	}
}

// cfChildWritesAsStepUser runs a fake child that records its credential, and
// checks that each write ran as the step user and made a file of mode 0600.
func cfChildWritesAsStepUser(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)
	rec := filepath.Join(e.stepRoot, "creds")

	id := e.id
	id.exe = cfFakeChild(t, e.base, rec)

	root, err := os.OpenRoot(e.stepRoot)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	t.Cleanup(func() { closeRoot(root) })

	if err = id.mkdir(root, "s-0"); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	sDir := filepath.Join(e.stepRoot, "s-0")

	files := []protocol.CredentialFile{cfFile("key.json", "KUBECONFIG", []byte("secret"))}

	got, err := writeProfileFiles(files, id, sDir)
	if err != nil {
		t.Fatalf("writeProfileFiles: %v", err)
	}

	want := "KUBECONFIG=" + filepath.Join(sDir, profileDir, "key.json")
	if len(got) != 1 || got[0] != want {
		t.Fatalf("variable lines = %q, want %q", got, want)
	}

	cfCheckRecord(t, rec)

	uid, mode := owner(t, filepath.Join(sDir, profileDir, "key.json"))
	if uid != stepUID || mode.Perm() != 0o600 {
		t.Fatalf("key.json = owner %d, mode %v, want the step user and 0600", uid, mode)
	}
}

// cfCheckRecord checks that each user and group in the record rec of the fake
// child is the step user and the step group.
func cfCheckRecord(t *testing.T, rec string) {
	t.Helper()

	raw, err := os.ReadFile(filepath.Clean(rec))
	if err != nil {
		t.Fatalf("read the record of the fake child: %v", err)
	}

	ids := strings.Fields(string(raw))
	if len(ids) == 0 || len(ids)%2 != 0 {
		t.Fatalf("record = %q, want pairs of user and group", raw)
	}

	for i := 0; i < len(ids); i += 2 {
		if ids[i] != strconv.Itoa(stepUID) || ids[i+1] != strconv.Itoa(stepGID) {
			t.Fatalf("the child ran as %s:%s, want %d:%d", ids[i], ids[i+1], stepUID, stepGID)
		}
	}
}
