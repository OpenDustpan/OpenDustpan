//go:build e2e

package e2e_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

const (
	localServerPage    = "docs/guides/local-server.md"
	localServerTimeout = 90 * time.Second
	localServerDirMode = 0o750
	serverLogLines     = 6
)

// TestLocalServerGuideCommands runs each shell block of the page "Start a
// local server for these guides" in one bash session, in the order of the
// page, with a freshly built binary on PATH. The blocks share variables, as
// they do in the shell of a reader. The test fails when a command fails, and
// when the output does not show the role of the first administrator.
func TestLocalServerGuideCommands(t *testing.T) {
	t.Parallel()

	for _, tool := range []string{"openssl", "curl", "jq", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("the page needs %s: %v", tool, err)
		}
	}

	cmds, err := e2e.CollectCommands(repoRoot(t), []string{localServerPage})
	if err != nil {
		t.Fatal(err)
	}

	var script strings.Builder

	script.WriteString("set -euo pipefail\n")

	for _, c := range cmds {
		script.WriteString(c.Text())
		script.WriteString("\n")
	}

	work := t.TempDir()
	bin := filepath.Join(work, "bin")

	if err = os.MkdirAll(bin, localServerDirMode); err != nil {
		t.Fatal(err)
	}

	built := e2e.BuildBinaryWithVersion(t.Context(), t, bin, "v0.1.0")
	if err = os.Rename(built, filepath.Join(bin, "opendustpan")); err != nil {
		t.Fatal(err)
	}

	// The page ends with its stop command. This cleanup covers a run that fails
	// before that command.
	t.Cleanup(func() { stopLocalServer(t, work) })

	ctx, cancel := context.WithTimeout(t.Context(), localServerTimeout)
	defer cancel()

	run := exec.CommandContext(ctx, "bash", "-s")
	run.Stdin = strings.NewReader(script.String())
	run.Dir = work
	run.Env = []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"),
		"HOME=" + work,
		"TMPDIR=" + work,
	}

	out, runErr := run.CombinedOutput()
	if runErr != nil {
		t.Fatalf("the page commands failed: %v\n%s\nserver log, last lines:\n%s",
			runErr, out, serverLogTail(work))
	}

	if !strings.Contains(string(out), "site-administrator") {
		t.Fatalf("the redeem of the page did not answer the role site-administrator:\n%s", out)
	}
}

// serverLogTail answers the last lines of the server log that the page makes
// in the work directory, or the reason that it cannot read them.
func serverLogTail(work string) string {
	root, err := os.OpenRoot(work)
	if err != nil {
		return err.Error()
	}

	raw, readErr := root.ReadFile("dustpan-local/serve.log")
	if closeErr := root.Close(); readErr != nil || closeErr != nil {
		return fmt.Sprint(readErr, closeErr)
	}

	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) > serverLogLines {
		lines = lines[len(lines)-serverLogLines:]
	}

	return strings.Join(lines, "\n")
}

// stopLocalServer ends the server that the page started, when its process ID
// file exists and the process runs.
func stopLocalServer(t *testing.T, work string) {
	t.Helper()

	root, err := os.OpenRoot(work)
	if err != nil {
		return
	}

	raw, readErr := root.ReadFile("dustpan-local/serve.pid")
	if closeErr := root.Close(); closeErr != nil {
		t.Logf("close the work directory: %v", closeErr)
	}

	pid, convErr := strconv.Atoi(strings.TrimSpace(string(raw)))
	if readErr != nil || convErr != nil || pid <= 1 {
		return
	}

	// An error here means that the page stopped the server already.
	if killErr := syscall.Kill(pid, syscall.SIGTERM); killErr != nil {
		t.Logf("stop the server: %v", killErr)
	}
}
