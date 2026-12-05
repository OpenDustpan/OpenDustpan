package release

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// argCount is the number of arguments of each step: the step, the version
// and the directory.
const argCount = 3

const usage = "usage: release build <version> <outdir>\n       release verify <version> <dir>\n"

// Run is the command line of the release steps:
//
//	release build <version> <outdir>
//	release verify <version> <dir>
//
// build runs in the root of the work tree. Run returns the exit code: 0 when
// the step passes, 1 when it fails. Each failure is one line on stderr that
// names the command that helps.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) != argCount {
		writeText(stderr, usage)

		return 1
	}

	switch args[0] {
	case "build":
		return runBuild(ctx, args[1], args[2], stdout, stderr)
	case "verify":
		return runVerify(args[1], args[2], stdout, stderr)
	default:
		writeText(stderr, usage)

		return 1
	}
}

func runBuild(ctx context.Context, version, outdir string, stdout, stderr io.Writer) int {
	// Allowlist of the version at the boundary, before any other step. The
	// message never shows the value. Defense in depth: Build checks the
	// version too; this check stays so that the command line never passes an
	// unchecked value on, and it does not rely on Build.
	if err := CheckVersion(version); err != nil {
		return fail(stderr, "release-build", err.Error()+": run make release-build VERSION=v0.1.0")
	}

	if outdir == "" {
		writeText(stderr, usage)

		return 1
	}

	help := "run make release-build VERSION=" + version

	root, err := workTreeRoot()
	if err != nil {
		return fail(stderr, "release-build", err.Error()+"; "+help)
	}

	err = Build(ctx, BuildOptions{
		Root:    root,
		Version: version,
		OutDir:  outdir,
		Tools:   NewExecToolchain(root, stdout, stderr),
	})

	switch {
	case err == nil:
		return writeText(stdout, "release-build: "+version+": four archives and SHA256SUMS are written\n")
	case errors.Is(err, ErrRecordCheck):
		return fail(stderr, "release-build", err.Error()+"; run make release-record-check VERSION="+version)
	case errors.Is(err, ErrMissingSource):
		return fail(stderr, "release-build", err.Error()+"; restore it at the tree root, then run make licenses")
	default:
		return fail(stderr, "release-build", err.Error()+"; fix the cause, then "+help)
	}
}

func runVerify(version, dir string, stdout, stderr io.Writer) int {
	// Allowlist of the version at the boundary. The message never shows the
	// value. Defense in depth: Verify checks the version too; this check
	// stays so that it does not rely on Verify.
	if err := CheckVersion(version); err != nil {
		return fail(stderr, "release-verify", err.Error()+": run make release-verify VERSION=v0.1.0")
	}

	if err := Verify(version, dir); err != nil {
		return fail(stderr, "release-verify",
			err.Error()+"; rebuild the set, then run make release-verify VERSION="+version)
	}

	return writeText(stdout, "release-verify: "+version+": four archives and SHA256SUMS are good\n")
}

// writeText writes text to w. It returns the exit code: 0 when the write
// passed, 1 when it failed.
func writeText(w io.Writer, text string) int {
	if _, err := io.WriteString(w, text); err != nil {
		return 1
	}

	return 0
}

// errNotRoot is returned when the current directory is not the root of the
// work tree.
var errNotRoot = errors.New("the current directory is not the root of the work tree")

// workTreeRoot returns the current directory when it is the root of the work
// tree.
func workTreeRoot() (string, error) {
	root, err := os.Getwd()
	if err != nil {
		return "", errNotRoot
	}

	for _, name := range []string{"go.mod", filepath.Join("cmd", "opendustpan"), "scripts"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			return "", errNotRoot
		}
	}

	return root, nil
}

// fail writes one line to stderr and returns the exit code 1. The line has
// no control character, so that a value in it cannot add a line to a log.
func fail(stderr io.Writer, tool, message string) int {
	writeText(stderr, tool+": "+noControl(message)+"\n")

	return 1
}

// noControl removes the ASCII control characters from s.
func noControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}

		return r
	}, s)
}
