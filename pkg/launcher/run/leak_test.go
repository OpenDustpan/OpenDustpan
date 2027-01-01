package run_test

import (
	"os"
	"path"
	"syscall"
	"testing"

	"go.uber.org/goleak"

	"opendustpan.org/opendustpan/internal/source/fileset/launcherfiles"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// TestMain runs a step program when the test binary starts as one, and
// else fails the package when a test leaves a goroutine running.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "failed-preview-child" {
		syscall.Exit(failedPreview())
	}

	// The step child starts as the test binary under its own name.
	if path.Base(os.Args[0]) == launcher.StepChild {
		// The test binary must end with the code of the child, and the code
		// is not the result of the tests: only syscall.Exit gives it.
		syscall.Exit(stepchild.Main(os.Args[1:], os.Stderr, &stepchild.IO{
			Stdin: os.Stdin, Stdout: os.Stdout, Environ: os.Environ(), Sys: stepchild.Real(),
			Files: launcherfiles.Unpacker{},
		}))
	}

	// The sweep helper starts as the test binary under its own name. Only the
	// report list runs: the real lists would signal the other children of the
	// test process.
	if path.Base(os.Args[0]) == launcher.SweepHelper {
		syscall.Exit(sweepHelperProgram(os.Args[1:]))
	}

	if mode := os.Getenv(helperVar); mode != "" {
		stepProgram(mode)

		return
	}

	goleak.VerifyTestMain(m)
}

// failedPreview checks for an inherited capture file, writes both streams
// and exits with a nonzero code like a failed preview.
func failedPreview() int {
	for fd := 3; fd < 256; fd++ {
		var stat syscall.Stat_t
		if syscall.Fstat(fd, &stat) == nil && stat.Mode&syscall.S_IFMT == syscall.S_IFREG && stat.Nlink == 0 {
			return 8
		}
	}
	if _, err := os.Stderr.WriteString("stderr HIDDEN\n"); err != nil {
		return 9
	}
	const doc = `{"steps":[],"config":{"key":"PRIVATE"},"diagnostics":[` +
		`{"severity":"error","message":"error: HIDDEN","urn":"urn:pulumi:HIDDEN"}]}`
	if _, err := os.Stdout.WriteString(doc); err != nil {
		return 10
	}
	return 7
}
