package main

import (
	"bytes"
	"debug/buildinfo"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// buildLauncher builds the launcher binary in a new directory.
func buildLauncher(t *testing.T) string {
	t.Helper()

	bin := filepath.Join(t.TempDir(), launcher.Binary)

	cmd := goCommand(t, "build", "-o", bin, ".")
	cmd.Env = append(cmd.Env, "CGO_ENABLED=0")

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the launcher: %v\n%s", err, out)
	}

	return bin
}

// TestLauncherBuiltWithoutCgo checks that the launcher binary, built as the
// Makefile builds it, records CGO_ENABLED=0 in its build settings. A binary
// with cgo cannot set a flag on each thread of the runtime with
// AllThreadsSyscall, so the launcher must stay a binary with no cgo.
func TestLauncherBuiltWithoutCgo(t *testing.T) {
	t.Parallel()

	info, err := buildinfo.ReadFile(buildLauncher(t))
	if err != nil {
		t.Fatalf("read the build settings: %v", err)
	}

	cgo := ""

	for _, s := range info.Settings {
		if s.Key == "CGO_ENABLED" {
			cgo = s.Value
		}
	}

	if cgo != "0" {
		t.Fatalf("CGO_ENABLED = %q, want \"0\"", cgo)
	}
}

// startLauncher runs the binary with args and the extra file fd3 as file
// descriptor 3, and returns its exit code and its standard error.
func startLauncher(t *testing.T, bin string, fd3 *os.File, args ...string) (int, string) {
	t.Helper()

	var stderr bytes.Buffer

	cmd := command(bin, args...)
	cmd.Stderr = &stderr
	// The launcher of a claim with no proxy variable runs no probe. The test
	// does not depend on the proxy variables of the host that runs it.
	cmd.Env = withoutProxyEnv(cmd.Environ())

	if fd3 != nil {
		cmd.ExtraFiles = []*os.File{fd3}
	}

	err := cmd.Run()

	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run the launcher: %v", err)
	}

	return cmd.ProcessState.ExitCode(), stderr.String()
}

// withoutProxyEnv returns environ without the four proxy variables.
func withoutProxyEnv(environ []string) []string {
	var out []string

	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if name == "HTTP_PROXY" || name == "HTTPS_PROXY" || name == "http_proxy" || name == "https_proxy" {
			continue
		}

		out = append(out, kv)
	}

	return out
}

// TestTheBinary drives the modes of the binary that need no server: the
// command line, the handoff from a pipe only, and the copy.
func TestTheBinary(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the mode run needs Linux")
	}

	bin := buildLauncher(t)
	memDir := "/dev/shm"

	if !onMemory(memDir) {
		t.Skip("needs /dev/shm on tmpfs")
	}

	const sample = "dph_" + "0123456789abcdef"

	tokenFile := fileWith(t, sample)

	runArgs := func(handoff string) []string {
		return []string{
			"run", "--server", "https://127.0.0.1:1", "--handoff", handoff, "--secrets-dir", memDir,
			"--work-dir", t.TempDir(),
		}
	}

	cases := []struct {
		name string
		fd3  *os.File
		args []string
		code launcher.ExitCode
		text string
	}{
		{"unknown mode", nil, []string{"walk"}, launcher.ExitUsage, "unknown mode"},
		{
			"token in argv", nil,
			[]string{"run", "--server", "https://x", "--handoff", "pipe", "--token", sample},
			launcher.ExitUsage, "unknown flag",
		},
		{"no handoff pipe", nil, runArgs("pipe"), launcher.ExitHandoff, "handoff"},
		{"handoff from a file", tokenFile, runArgs("pipe"), launcher.ExitHandoff, "not a pipe"},
		{"handoff vsock", nil, runArgs("vsock"), launcher.ExitHandoff, "handoff=vsock"},
	}

	// A test directory on tmpfs would pass the check: the case runs only on
	// a disk. The path stays short, because the launcher refuses a memory
	// volume directory above 55 bytes. A directory of the test root is too
	// long for that.
	disk := filepath.Join(os.TempDir(), "d"+strconv.Itoa(os.Getpid()))
	if err := os.Mkdir(disk, 0o700); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if rmErr := os.RemoveAll(disk); rmErr != nil {
			t.Errorf("remove the disk directory: %v", rmErr)
		}
	})

	if !onMemory(disk) {
		cases = append(cases, struct {
			name string
			fd3  *os.File
			args []string
			code launcher.ExitCode
			text string
		}{"secrets on a disk", nil, []string{
			"run", "--server", "https://127.0.0.1:1", "--handoff", "pipe",
			"--secrets-dir", disk, "--work-dir", t.TempDir(),
		}, launcher.ExitSandbox, "tmpfs"})
	}

	for _, tc := range cases {
		code, stderr := startLauncher(t, bin, tc.fd3, tc.args...)
		if code != int(tc.code) || !strings.Contains(stderr, tc.text) || strings.Contains(stderr, sample) {
			t.Errorf("%s: exit %d %q, want %d with %q and no token", tc.name, code, stderr, tc.code, tc.text)
		}
	}

	copiesItself(t, bin)
}

// copiesItself runs the mode copy of bin.
func copiesItself(t *testing.T, bin string) {
	t.Helper()

	dest := t.TempDir()
	if code, stderr := startLauncher(t, bin, nil, "copy", "--dest", dest); code != 0 {
		t.Fatalf("copy: exit %d %s", code, stderr)
	}

	info, err := os.Stat(filepath.Join(dest, launcher.Binary))
	if err != nil || info.Mode().Perm() != launcher.ModeBinary {
		t.Fatalf("copy = %v, %v; want the binary with mode 0711", info, err)
	}
}

// fileWith returns a regular file that holds data, open for reading.
func fileWith(t *testing.T, data string) *os.File {
	t.Helper()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte(data), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	f, err := os.OpenInRoot(dir, "token")
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := f.Close(); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	})

	return f
}

// onMemory reports whether dir passes the check of a memory-backed volume.
func onMemory(dir string) bool {
	made, err := (launcher.TmpfsVolume{}).Prepare(dir)
	if err != nil {
		return false
	}

	return os.Remove(made) == nil
}

// TestTheBinaryDispatchesTheProxyMode checks that the name proxy reaches the
// proxy mode before the parse of the modes of the steps. The command line has
// only --listen, which the parse of a step refuses with the usage exit code,
// so any other exit code shows that the proxy mode ran.
func TestTheBinaryDispatchesTheProxyMode(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher hardens the process on Linux")
	}

	code, stderr := startLauncher(t, buildLauncher(t), nil, "proxy", "--listen", "127.0.0.1:1")

	if code == int(launcher.ExitUsage) || strings.Contains(stderr, "read the command line") {
		t.Fatalf("exit %d, stderr %q: the proxy mode did not run", code, stderr)
	}
}

// TestHelpPrintsTheFlagsAndStopsWithZero starts the built binary with each
// help flag. It prints each flag with its default on standard output and stops
// with exit code 0, and it needs no server and no handoff.
func TestHelpPrintsTheFlagsAndStopsWithZero(t *testing.T) {
	t.Parallel()

	bin := buildLauncher(t)

	for _, args := range [][]string{{"--help"}, {"-h"}, {"run", "--help"}} {
		var stdout, stderr bytes.Buffer

		cmd := command(bin, args...)
		cmd.Env = []string{}
		cmd.Stdout, cmd.Stderr = &stdout, &stderr

		if err := cmd.Run(); err != nil {
			t.Fatalf("%v: %v, stderr %q", args, err, stderr.String())
		}

		for _, want := range []string{"--work-dir", launcher.DefaultWorkDir, "--secrets-dir", launcher.DefaultSecretsDir} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("%v: stdout does not name %q", args, want)
			}
		}
	}
}

// TestTheBinaryRefusesAStepUserWithoutCapabilities starts the real binary with
// a step user as a user that holds no capability. The launcher ends with
// ExitSandbox and names the missing capability, and that exit code has the
// disposition release, so a coordinator releases the claim with it. The test
// skips for user 0, which holds the capabilities of the host.
func TestTheBinaryRefusesAStepUserWithoutCapabilities(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the mode run needs Linux")
	}

	if os.Getuid() == 0 {
		t.Skip("user 0 holds the capabilities of the host: run the test as another user")
	}

	if !onMemory("/dev/shm") {
		t.Skip("needs /dev/shm on tmpfs")
	}

	pr := handoffPipe(t, "dph_"+"0123456789abcdef")

	code, stderr := startLauncher(t, buildLauncher(t), pr, "run", "--server", "https://127.0.0.1:1",
		"--handoff", "pipe", "--secrets-dir", "/dev/shm", "--work-dir", t.TempDir(),
		"--step-uid", "3000", "--step-gid", "3000")

	if got := launcher.ExitCode(code); got != launcher.ExitSandbox ||
		launcher.DispositionFor(got) != launcher.DispositionRelease ||
		!strings.Contains(stderr, "capability CAP_SETUID is missing from the effective set.") {
		t.Fatalf("exit %d %q, want %d (release) and the missing capability", code, stderr, launcher.ExitSandbox)
	}
}

// handoffPipe returns the read end of a pipe that holds token. The caller gives
// it to the launcher as descriptor 3.
func handoffPipe(t *testing.T, token string) *os.File {
	t.Helper()

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := pr.Close(); closeErr != nil {
			t.Errorf("close the pipe: %v", closeErr)
		}
	})

	if _, err = pw.WriteString(token); err != nil {
		t.Fatal(err)
	}

	if err = pw.Close(); err != nil {
		t.Fatal(err)
	}

	return pr
}
