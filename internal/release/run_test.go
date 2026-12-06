package release_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/release"
)

// cliResult is the exit code and the output of one run of the command line.
type cliResult struct {
	code   int
	stdout string
	stderr string
}

// runCLI runs the command line.
func runCLI(t *testing.T, args ...string) cliResult {
	t.Helper()

	var out, errOut bytes.Buffer

	code := release.Run(t.Context(), args, &out, &errOut)

	return cliResult{code: code, stdout: out.String(), stderr: errOut.String()}
}

// checkOneLine checks that stderr is one line that starts with prefix and
// holds want.
func checkOneLine(t *testing.T, stderr, prefix, want string) {
	t.Helper()

	if !strings.HasPrefix(stderr, prefix) || strings.Count(stderr, "\n") != 1 || !strings.HasSuffix(stderr, "\n") {
		t.Errorf("stderr %q, want one line that starts with %q", stderr, prefix)
	}

	if !strings.Contains(stderr, want) {
		t.Errorf("stderr %q, want %q", stderr, want)
	}
}

// TestRunRefusesABadVersion sends a version outside the allowlist to each
// step of the command line. The refusal is one line with the command that
// helps, it does not show the value, and the build writes no file.
func TestRunRefusesABadVersion(t *testing.T) {
	t.Parallel()

	for _, version := range append(badVersions(), "v9.9.9\x1b[31m") {
		t.Run(strings.ReplaceAll(version, "\n", "_"), func(t *testing.T) {
			t.Parallel()

			outdir := filepath.Join(t.TempDir(), "out")

			res := runCLI(t, "build", version, outdir)
			if res.code != 1 {
				t.Errorf("build exit code %d, want 1", res.code)
			}

			checkOneLine(t, res.stderr, "release-build: bad version", "make release-build VERSION=v0.1.0")

			if _, err := os.Stat(outdir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("build made %s (stat: %v), want no file", outdir, err)
			}

			res = runCLI(t, "verify", version, writeSet(t, nil))
			if res.code != 1 {
				t.Errorf("verify exit code %d, want 1", res.code)
			}

			checkOneLine(t, res.stderr, "release-verify: bad version", "make release-verify VERSION=v0.1.0")

			// The fixed text holds v0.1.0, so a version that is part of it
			// cannot show a leak.
			fixed := "for example v0.1.0: run make release-verify VERSION=v0.1.0"
			if !strings.Contains(fixed, version) && strings.Contains(res.stderr, version) {
				t.Errorf("stderr %q shows the value", res.stderr)
			}
		})
	}
}

// TestRunRefusesBadArguments sends a wrong argument list.
func TestRunRefusesBadArguments(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{
		nil,
		{"build"},
		{"build", testVersion},
		{"verify", testVersion, "a", "b"},
		{"upload", testVersion, "dir"},
		{"build", testVersion, ""},
	} {
		res := runCLI(t, args...)
		if res.code != 1 || res.stdout != "" || !strings.HasPrefix(res.stderr, "usage: release build") {
			t.Errorf(
				"%q: exit code %d, stdout %q, stderr %q, want 1 and the usage",
				args,
				res.code,
				res.stdout,
				res.stderr,
			)
		}
	}
}

// TestRunBuildNeedsTheWorkTreeRoot runs build in a directory that is not the
// root of the work tree: the test directory of this package.
func TestRunBuildNeedsTheWorkTreeRoot(t *testing.T) {
	t.Parallel()

	outdir := filepath.Join(t.TempDir(), "out")

	res := runCLI(t, "build", testVersion, outdir)
	if res.code != 1 {
		t.Errorf("exit code %d, want 1", res.code)
	}

	checkOneLine(
		t,
		res.stderr,
		"release-build: the current directory is not the root",
		"make release-build VERSION="+testVersion,
	)

	if _, err := os.Stat(outdir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("build made %s (stat: %v), want no file", outdir, err)
	}
}

// TestRunVerify runs verify on a good set and on a refused set.
func TestRunVerify(t *testing.T) {
	t.Parallel()

	res := runCLI(t, "verify", testVersion, writeSet(t, nil))
	if res.code != 0 || res.stderr != "" {
		t.Fatalf("exit code %d, stderr %q, want 0 and no error", res.code, res.stderr)
	}

	if want := "release-verify: " + testVersion + ": four archives and SHA256SUMS are good\n"; res.stdout != want {
		t.Errorf("stdout %q, want %q", res.stdout, want)
	}

	dir := writeSet(t, packArchive(t, plus(fileEntry("evil", "x", 0o755))))

	res = runCLI(t, "verify", testVersion, dir)
	if res.code != 1 || res.stdout != "" {
		t.Errorf("exit code %d, stdout %q, want 1 and no output", res.code, res.stdout)
	}

	checkOneLine(t, res.stderr, "release-verify: archive content: "+testArchive+" holds evil",
		"; rebuild the set, then run make release-verify VERSION="+testVersion)
}

// TestRunVerifyKeepsControlCharactersOut gives a set directory whose name
// holds a newline. The refusal stays one line.
func TestRunVerifyKeepsControlCharactersOut(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "set") + "\nrelease-verify: forged"

	res := runCLI(t, "verify", testVersion, dir)
	if res.code != 1 {
		t.Errorf("exit code %d, want 1", res.code)
	}

	checkOneLine(t, res.stderr, "release-verify: missing file", "make release-verify VERSION="+testVersion)
}
