//go:build linux

package run_test

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"

	"opendustpan.org/opendustpan/pkg/launcher/procwalk"
)

// sweepHelperProgram is the program of the test binary that the launcher code
// starts as the sweep helper. The list "report" applies the hardening of the
// real helper and writes the state that the kernel holds. It signals nobody.
//
// PR_SET_NO_NEW_PRIVS is an attribute of one thread, and /proc/self/status
// shows the main thread only. The Go runtime can move this goroutine to
// another thread at any time. Thus the program locks the goroutine to its
// thread before the hardening, and reads /proc/thread-self/status: the
// report shows the flag of the thread that set it. The launcher binary sets
// the flag on each thread before it starts a mode; this program is the test
// binary and does not do that step.
func sweepHelperProgram(args []string) int {
	if len(args) != 1 || args[0] != "report" {
		return 1
	}

	// The program ends with syscall.Exit, so the lock stays to the end.
	runtime.LockOSThread()

	sys, err := procwalk.RealHelperSystem()
	if err != nil || sys.SetNoNewPrivs() != nil || sys.SetNotDumpable() != nil {
		return 2
	}

	status, err := os.ReadFile("/proc/thread-self/status")
	if err != nil {
		return 3
	}

	nnp := ""

	for line := range strings.SplitSeq(string(status), "\n") {
		if v, ok := strings.CutPrefix(line, "NoNewPrivs:"); ok {
			nnp = strings.TrimSpace(v)
		}
	}

	dumpable, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, 3, 0, 0) // PR_GET_DUMPABLE
	if errno != 0 {
		return 4
	}

	sid, err := sys.Getsid()
	if err != nil {
		return 5
	}

	_, werr := fmt.Fprintf(os.Stdout, "NoNewPrivs=%s dumpable=%d env=%d sid_is_pid=%t\n",
		nnp, dumpable, len(os.Environ()), sid == os.Getpid())
	if werr != nil {
		return 6
	}

	return 0
}
