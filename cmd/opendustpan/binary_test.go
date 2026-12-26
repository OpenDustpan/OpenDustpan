package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"testing"
)

// buildBinary builds the command of the working directory of the test and returns
// the directory of the binary.
func buildBinary(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	cmd := exec.CommandContext(t.Context(), "go", "install", ".")
	cmd.Env = append(os.Environ(), "GOBIN="+dir)

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the binary: %v\n%s", err, out)
	}

	return dir
}

// runBinary runs cmd in dir with only the variables env, and returns its standard
// error. A failure of the command itself is a result, and not a fault. The command
// line of cmd is constant: a value of the test goes to the binary in a variable.
func runBinary(t *testing.T, cmd *exec.Cmd, dir string, env ...string) string {
	t.Helper()

	var stderr bytes.Buffer

	cmd.Dir, cmd.Stderr = dir, &stderr
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, env...)

	err := cmd.Run()
	if _, ok := errors.AsType[*exec.ExitError](err); err != nil && !ok {
		t.Fatalf("run the binary: %v", err)
	}

	return stderr.String()
}
