package main

import (
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestSecretsDirRefusesHostilePath changes only the umask of the child process.
// MkdirTemp requests 0700 under the same tmpfs parent in both runs.
func TestSecretsDirRefusesHostilePath(t *testing.T) {
	t.Parallel()

	needMemory(t)

	parent, err := (launcher.TmpfsVolume{}).Prepare(memoryVolume)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if removeErr := os.RemoveAll(parent); removeErr != nil {
			t.Error(removeErr)
		}
	})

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

	if err = os.WriteFile(cert, data, 0o600); err != nil {
		t.Fatal(err)
	}

	bin := buildLauncher(t)
	args := []string{"run", "--server", ts.URL, "--handoff", "pipe", "--secrets-dir", parent}

	// Mask the owner write bit too. The new private directory gets 0500.
	code, output := runWithSecretsMask(t, bin, cert, "0277", args)
	checkSecretsRefusal(t, code, output)

	if requests.Load() != 0 {
		t.Error("the launcher contacted the session server before refusing the directory")
	}

	if _, err = os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the step marker must be absent, stat error = %v", err)
	}

	if entries, readErr := os.ReadDir(parent); readErr != nil || len(entries) != 0 {
		t.Fatalf("want an empty tmpfs parent, got %d entries, error %v", len(entries), readErr)
	}

	code, _ = runWithSecretsMask(t, bin, cert, "0077", args)
	if _, err = os.Stat(marker); err != nil || code != int(launcher.ExitOK) {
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

	if mask == "0277" {
		if left, readErr := io.ReadAll(pipe); readErr != nil || string(left) != token {
			t.Error("the handoff must stay unread on refusal")
		}
	}

	return cmd.ProcessState.ExitCode(), string(out)
}

func checkSecretsRefusal(t *testing.T, code int, output string) {
	t.Helper()

	const reason = "the place is not safe to run in: " +
		"the directory of the launcher does not have the mode 0700 and the user of the launcher"

	// A launcher that holds capabilities first logs that it starts again without them.
	if code != int(launcher.ExitSandbox) || strings.Count(output, `msg="prepare the secrets directory"`) != 1 ||
		!strings.Contains(output, `error="`+reason+`"`) {
		t.Errorf("exit %d %s, want exit %d and one refusal of the directory mode",
			code, output, launcher.ExitSandbox)
	}
}
