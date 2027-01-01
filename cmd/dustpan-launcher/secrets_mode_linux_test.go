package main

import (
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestSecretsDirRefusesHostilePath changes only the umask of the child process.
// MkdirTemp requests 0700 under the same tmpfs parent in both runs.
func TestSecretsDirRefusesHostilePath(t *testing.T) {
	t.Parallel()

	needMemory(t)

	// Mask the owner write bit too. The new private directory gets 0500.
	testSecretsRefusal(t, memoryTempDir(t), "0277",
		"the directory of the launcher does not have the mode 0700 and the user of the launcher")
}

func TestTheBinaryRefusesSecretsOnDisk(t *testing.T) {
	t.Parallel()

	testSecretsRefusal(t, diskSecretsDir(t), "0077", "the secrets directory is not on tmpfs or ramfs")
}

// diskSecretsDir checks the actual directory independently of TmpfsVolume.
// A long TMPDIR or one on tmpfs must not hide a disk available elsewhere.
func diskSecretsDir(t *testing.T) string {
	t.Helper()

	for _, root := range []string{os.TempDir(), "/tmp", "/var/tmp"} {
		if !filepath.IsAbs(root) {
			continue
		}

		dir, err := makeShortDiskDir(root)
		if err != nil {
			t.Logf("create a disk fixture in %s: %v", root, err)

			continue
		}

		t.Cleanup(func() {
			if removeErr := os.RemoveAll(dir); removeErr != nil {
				t.Error(removeErr)
			}
		})

		if len(dir) <= launcher.MaxSecretsDirBytes && privateDiskDir(t, dir) {
			return dir
		}
	}

	const missing = "need a short writable secrets directory outside tmpfs and ramfs"
	if os.Getenv("CI") != "" {
		t.Fatal(missing)
	}

	t.Skip(missing)

	return ""
}

// makeShortDiskDir keeps the test name out of the 55-byte path budget
// and lets the caller try another root when this one is on tmpfs.
func makeShortDiskDir(root string) (string, error) {
	dir, err := os.MkdirTemp(root, "d")
	if err != nil {
		return "", fmt.Errorf("make a short disk directory: %w", err)
	}

	return dir, nil
}

func privateDiskDir(t *testing.T, dir string) bool {
	t.Helper()

	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Logf("need a private directory with mode 0700 at %s, stat error %v", dir, err)

		return false
	}

	var st unix.Statfs_t
	if err = unix.Statfs(dir, &st); err != nil {
		t.Logf("read the file system of %s: %v", dir, err)

		return false
	}

	kind := diskFixtureMagic(st.Type)

	return kind != unix.TMPFS_MAGIC && kind != unix.RAMFS_MAGIC
}

// Linux can report the ramfs magic as a negative signed 32-bit value.
func diskFixtureMagic[T int32 | int64 | uint32](kind T) int64 {
	return int64(kind) & 0xffffffff
}

func testSecretsRefusal(t *testing.T, parent, mask, reason string) {
	t.Helper()

	marker := filepath.Join(t.TempDir(), "started")
	srv := newSessionServer()
	srv.steps = []protocol.Step{
		{
			Name:             "mark",
			Role:             "hook",
			Args:             []string{"/bin/touch", marker},
			Env:              nil,
			Dir:              "",
			Timeout:          0,
			AllowFailure:     false,
			ChangesResources: false,
			CountResources:   false,
			TakesValues:      false,
			Outputs:          nil,
		},
	}

	var requests atomic.Int64

	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	cert := filepath.Join(t.TempDir(), "server.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: ts.Certificate().Raw})

	if err := os.WriteFile(cert, data, 0o600); err != nil {
		t.Fatal(err)
	}

	bin := buildLauncher(t)
	args := []string{"run", "--server", ts.URL, "--handoff", "pipe", "--secrets-dir", parent}

	code, output := runWithSecretsMask(t, bin, cert, mask, args)
	checkSecretsRefusal(t, code, output, reason)

	if requests.Load() != 0 {
		t.Error("the launcher contacted the session server before refusing the directory")
	}

	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the step marker must be absent, stat error = %v", err)
	}

	if entries, readErr := os.ReadDir(parent); readErr != nil || len(entries) != 0 {
		t.Fatalf("want an empty secrets parent, got %d entries, error %v", len(entries), readErr)
	}

	// Only the memory fixture can run the step with the correct mode.
	if mask == "0077" {
		return
	}

	code, _ = runWithSecretsMask(t, bin, cert, "0077", args)
	if _, err := os.Stat(marker); err != nil || code != int(launcher.ExitOK) {
		t.Fatalf("control exit %d, marker error %v, want a successful step", code, err)
	}
}

func runWithSecretsMask(t *testing.T, bin, cert, mask string, args []string) (int, string) {
	t.Helper()

	const token = "dph_" + "0123456789abcdef"

	pipe := handoffPipe(t, token)
	work := t.TempDir()
	// The launcher opens steps before it prepares secrets. Keep its mode fixed.
	if err := os.Mkdir(filepath.Join(work, "steps"), launcher.ModeDir); err != nil {
		t.Fatal(err)
	}

	cmd := command("/bin/sh", "-c", `umask "$1" && shift && exec "$@"`, "launcher", mask, bin)
	cmd.Args = append(cmd.Args, args...)
	cmd.Args = append(cmd.Args, "--work-dir", work)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SSL_CERT_FILE=" + cert}
	cmd.ExtraFiles = []*os.File{pipe}

	out, err := cmd.CombinedOutput()

	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}

	if strings.Contains(string(out), token) {
		t.Fatal("the launcher printed the handoff")
	}

	if err != nil {
		if left, readErr := io.ReadAll(pipe); readErr != nil || string(left) != token {
			t.Error("the handoff must stay unread on refusal")
		}
	}

	return cmd.ProcessState.ExitCode(), string(out)
}

func checkSecretsRefusal(t *testing.T, code int, output, reason string) {
	t.Helper()

	want := launcher.ErrSandbox.Error() + ": " + reason

	// A launcher that holds capabilities first logs that it starts again without them.
	if code != int(launcher.ExitSandbox) || strings.Count(output, "level=ERROR") != 1 ||
		strings.Count(output, `msg="prepare the secrets directory"`) != 1 ||
		!strings.HasSuffix(output, `error="`+want+`"`+"\n") {
		t.Errorf("exit %d, want exit %d and one refusal with reason %q", code, launcher.ExitSandbox, want)
	}
}
