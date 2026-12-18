//go:build linux

package run

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// startReportHelper starts the helper command of this binary with the list
// report, through the start path of the launcher, and returns what it wrote.
func startReportHelper(t *testing.T) string {
	t.Helper()

	sys, err := newLinuxSys()
	if err != nil {
		t.Fatalf("open /proc: %v", err)
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}

	cmd := helperCmd(t.Context(), nil, "report")
	cmd.Stdout = pw

	h, err := startSweepHelper(cmd, sys)
	if err != nil {
		t.Fatalf("start the helper: %v", err)
	}

	if err = pw.Close(); err != nil {
		t.Fatalf("close the write end: %v", err)
	}

	exit, err := h.Wait()
	if err != nil || exit.Code != 0 || exit.Signal != 0 {
		t.Fatalf("wait = %+v, %v, want exit code 0", exit, err)
	}

	// The helper stays a zombie child until the launcher reaps it.
	if err = sys.reap(h.PID); err != nil {
		t.Fatalf("reap: %v", err)
	}

	if err = h.Done(); err != nil {
		t.Fatalf("release: %v", err)
	}

	out, err := io.ReadAll(pr)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if err = pr.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	return string(out)
}

// TestSweepHelperGuardsOnTheRealKernel starts the test binary as the helper
// through the launcher start path. The helper reports no_new_privs 1, not
// dumpable, no variable and a session of its own.
func TestSweepHelperGuardsOnTheRealKernel(t *testing.T) {
	t.Parallel()

	got := strings.TrimSpace(startReportHelper(t))
	if got != "NoNewPrivs=1 dumpable=0 env=0 sid_is_pid=true" {
		t.Fatalf("report = %q", got)
	}
}

// TestHelperRunnerIgnoresAReplacedCopy puts a script named like the helper in a
// directory that a step could write, replaces the copy with a script that writes a marker, and
// starts the helper. The helper runs the real binary and no marker exists.
func TestHelperRunnerIgnoresAReplacedCopy(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	script := "#!/bin/sh\necho ran > " + marker + "\n"

	if err := os.WriteFile(filepath.Join(dir, "dustpan-sweep-helper"), []byte(script), 0o600); err != nil {
		t.Fatalf("write the script: %v", err)
	}

	if got := strings.TrimSpace(startReportHelper(t)); !strings.HasPrefix(got, "NoNewPrivs=1") {
		t.Fatalf("report = %q, want the real helper", got)
	}

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the script of the replaced copy ran")
	}
}

// unreadableStatSys is the real system with a /proc that cannot read a stat
// file.
type unreadableStatSys struct{ *linuxSys }

func (u unreadableStatSys) proc() procFiles {
	p := u.linuxSys.proc()
	p.ReadFile = func(string) ([]byte, error) { return nil, fs.ErrPermission }

	return p
}

// TestStartSweepHelperFailsClosedOnAnUnreadableStart starts the helper with a
// /proc that cannot read its stat file. The launcher cannot prove the helper,
// so the start fails and gives no helper.
//
// Removal test: return the helper with start time 0 on the read error, and
// the start succeeds.
func TestStartSweepHelperFailsClosedOnAnUnreadableStart(t *testing.T) {
	t.Parallel()

	sys, err := newLinuxSys()
	if err != nil {
		t.Fatalf("open /proc: %v", err)
	}

	cmd := helperCmd(t.Context(), nil, "report")

	h, err := startSweepHelper(cmd, unreadableStatSys{sys})
	if err == nil || h != nil {
		t.Fatalf("start = %+v, %v, want a failure and no helper", h, err)
	}

	// The helper ends by itself after one pass. Reap it, so that no zombie
	// stays.
	if _, err = cmd.Process.Wait(); err != nil {
		t.Fatalf("reap the helper: %v", err)
	}
}
