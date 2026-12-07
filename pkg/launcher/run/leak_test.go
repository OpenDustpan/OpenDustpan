package run_test

import (
	"os"
	"path"
	"syscall"
	"testing"

	"go.uber.org/goleak"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// TestMain runs a step program when the test binary starts as one, and
// else fails the package when a test leaves a goroutine running.
func TestMain(m *testing.M) {
	// The step child starts as the test binary under its own name.
	if path.Base(os.Args[0]) == launcher.StepChild {
		// The test binary must end with the code of the child, and the code
		// is not the result of the tests: only syscall.Exit gives it.
		syscall.Exit(stepchild.Main(os.Args[1:], os.Stderr, &stepchild.IO{
			Stdin: os.Stdin, Stdout: os.Stdout, Environ: os.Environ(), Sys: stepchild.Real(),
		}))
	}

	if mode := os.Getenv(helperVar); mode != "" {
		stepProgram(mode)

		return
	}

	goleak.VerifyTestMain(m)
}
