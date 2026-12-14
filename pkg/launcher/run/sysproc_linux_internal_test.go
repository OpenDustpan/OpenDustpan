//go:build linux

package run

import (
	"os/exec"
	"syscall"
	"testing"
)

// TestSysProcAttrStartsASession checks the kernel directly, independently of
// the process identity that the launcher reads and stores for a running step.
func TestSysProcAttrStartsASession(t *testing.T) {
	t.Parallel()

	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	cmd.SysProcAttr = sysProcAttr()

	if err := cmd.Start(); err != nil {
		t.Fatalf("start step: %v", err)
	}

	t.Cleanup(func() { stopTestProcess(t, cmd) })

	pid := cmd.Process.Pid

	sid, _, errno := syscall.Syscall(syscall.SYS_GETSID, uintptr(pid), 0, 0)
	if errno != 0 {
		t.Fatalf("getsid(%d): %v", pid, errno)
	}

	group, err := syscall.Getpgid(pid)
	if err != nil {
		t.Fatalf("getpgid(%d): %v", pid, err)
	}

	if sid != uintptr(pid) || group != pid {
		t.Fatalf("session %d and process group %d, want both %d", sid, group, pid)
	}
}
