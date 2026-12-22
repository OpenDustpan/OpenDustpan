// Command runnertool is the tool of the job image that the real runner runs in
// the e2e suite. The suite puts it on the PATH of the image with the name of the
// CLI. The server does not send the source of a job yet, so the image holds the
// code, and the first command of a plan (tofu init, pulumi preview) copies it to the
// checkout. Then the program starts
// the real CLI in its place. No release ships it.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"
)

const (
	// codeDir is the directory of the code in the image.
	codeDir = "/e2e/code"
	// cliDir is the directory of the real CLI in the image.
	cliDir = "/e2e/cli"
)

var errNoName = errors.New("the program has no name")

func main() {
	if err := run(os.Args); err != nil {
		panic(err) // Only cmd/ may exit with a code, and the step must fail.
	}
}

// run returns only when the CLI did not start.
func run(args []string) error {
	if len(args) == 0 {
		return errNoName
	}

	if slices.Contains(args[1:], "init") || slices.Contains(args[1:], "preview") {
		if err := os.CopyFS(".", os.DirFS(codeDir)); err != nil {
			return fmt.Errorf("copy the code to the checkout: %w", err)
		}
	}

	cli := filepath.Join(cliDir, filepath.Base(args[0]))

	return fmt.Errorf("start %s: %w", cli, unix.Exec(cli, args, os.Environ()))
}
