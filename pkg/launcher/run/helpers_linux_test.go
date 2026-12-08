//go:build linux

package run_test

import (
	"context"
	"os"
	"os/exec"
	"syscall"
)

// nestedStep is a step that is a child subreaper. It starts a process that
// starts a daemon and exits, so the daemon goes to this step. The step prints
// the process ID of the daemon and exits, so the daemon goes to the launcher.
func nestedStep() {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, 36, 1, 0); errno != 0 {
		return
	}

	out, err := exec.CommandContext(context.Background(), "sh", "-c",
		`(sleep 300 >/dev/null 2>&1 3>&- & echo "pid=$!" >&3) 3>&1 >/dev/null`).Output()
	if err != nil {
		return
	}

	if _, err = os.Stdout.Write(out); err != nil {
		return
	}
}
