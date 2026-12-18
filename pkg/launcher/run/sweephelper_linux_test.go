//go:build linux

package run_test

import (
	"fmt"
	"os"
	"strings"
	"syscall"

	"opendustpan.org/opendustpan/pkg/launcher/procwalk"
)

// sweepHelperProgram is the program of the test binary that the launcher code
// starts as the sweep helper. The list "report" applies the hardening of the
// real helper and writes the state that the kernel holds. It signals nobody.
func sweepHelperProgram(args []string) int {
	if len(args) != 1 || args[0] != "report" {
		return 1
	}

	sys, err := procwalk.RealHelperSystem()
	if err != nil || sys.SetNoNewPrivs() != nil || sys.SetNotDumpable() != nil {
		return 2
	}

	status, err := os.ReadFile("/proc/self/status")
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
