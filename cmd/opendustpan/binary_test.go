package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// buildBinary builds the main package of the working directory of the test and
// returns the path of the binary.
func buildBinary(t *testing.T) string {
	t.Helper()

	bin := filepath.Join(t.TempDir(), "binary")

	out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("build the binary: %v\n%s", err, out)
	}

	return bin
}

// runBinary runs bin with args and only the variables env, and returns its standard
// error. A failure of the command itself is a result, and not a fault.
func runBinary(t *testing.T, bin string, env []string, args ...string) string {
	t.Helper()

	var stderr bytes.Buffer

	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, env...)
	cmd.Stderr = &stderr

	err := cmd.Run()
	if _, ok := errors.AsType[*exec.ExitError](err); err != nil && !ok {
		t.Fatalf("run the binary: %v", err)
	}

	return stderr.String()
}
