package main

import (
	"bytes"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"net"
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
// command line and the handoff from a pipe.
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
		{"no handoff pipe", nil, runArgs("pipe"), launcher.ExitHandoff, "handoff"},
		{"handoff from a file", tokenFile, runArgs("pipe"), launcher.ExitHandoff, "not a pipe"},
		{"handoff vsock", nil, runArgs("vsock"), launcher.ExitHandoff, "handoff=vsock"},
	}

	for _, tc := range cases {
		code, stderr := startLauncher(t, bin, tc.fd3, tc.args...)
		if code != int(tc.code) || !strings.Contains(stderr, tc.text) || strings.Contains(stderr, sample) {
			t.Errorf("%s: exit %d %q, want %d with %q and no token", tc.name, code, stderr, tc.code, tc.text)
		}
	}
}

// TestBinaryFlags checks the parser before run prepares a step or copy writes a file.
func TestBinaryFlags(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher hardens the process on Linux")
	}

	bin := buildLauncher(t)
	dir := t.TempDir()
	const sample = "dph_" + "0123456789abcdef"

	run := []string{"run", "--server", "https://server.invalid", "--handoff", "pipe", "--work-dir", dir}
	copyArgs := []string{"copy", "--dest", dir}

	for _, tc := range []struct {
		name   string
		args   []string
		reason string
	}{
		{"token in argv", append(run, "--token", sample), "unknown flag " + strconv.Quote("--token")},
		{"run repeated", append(run, "--work-dir", dir), "flag --work-dir is given twice"},
		{"run missing", append(run, "--secrets-dir"), "flag --secrets-dir needs a value"},
		{"run empty", append(run, "--secrets-dir", ""), "flag --secrets-dir needs a value"},
		{"copy empty", []string{"copy", "--dest", ""}, "flag --dest needs a value"},
		{"copy unknown", append(copyArgs, "--token", sample), "unknown flag " + strconv.Quote("--token")},
		{"copy repeated", append(copyArgs, "--dest", dir), "flag --dest is given twice"},
		{"copy missing", []string{"copy", "--dest"}, "flag --dest needs a value"},
	} {
		cmd := command(bin, tc.args...)
		cmd.Env = []string{}

		stdout, err := cmd.Output()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 64 {
			t.Errorf("%s: %v, want exit 64", tc.name, err)

			continue
		}

		stderr := string(exit.Stderr)
		want := " error=" + strconv.Quote(launcher.ErrUsage.Error()+": "+tc.reason) + "\n"
		if len(stdout) != 0 || strings.Count(stderr, "\n") != 1 || strings.Contains(stderr, sample) ||
			!strings.HasSuffix(stderr, want) {
			t.Errorf("%s: want only a diagnostic about %s and no token", tc.name, tc.reason)
		}
	}

	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("want an empty directory after refusal, got %d entries, error %v", len(entries), err)
	}
}

// TestBinaryHelperModeSelection checks that a tool cannot select a network
// mode through the arguments of a helper link.
func TestBinaryHelperModeSelection(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher hardens the process on Linux")
	}

	bin := buildLauncher(t)
	dir := t.TempDir()
	for _, tc := range []struct {
		name   string
		code   int
		reason string
	}{
		{launcher.HelperOpenTofu, helperFailed, "the OpenTofu helper takes only"},
		{launcher.HelperGit, helperFailed, "unknown git helper operation"},
		{launcher.StepChild, 1, "unknown operation"},
		{launcher.SweepHelper, int(launcher.ExitUsage), "the sweep helper takes pid1 or subreaper"},
	} {
		link := filepath.Join(dir, tc.name)
		if err := os.Link(bin, link); err != nil {
			t.Fatal(err)
		}

		for _, mode := range []string{proxyModeName, forwardModeName} {
			cmd := command(link, mode)
			cmd.Env = []string{}
			if tc.name == launcher.HelperOpenTofu || tc.name == launcher.HelperGit {
				cmd.Env = []string{launcher.EnvHelperSocket + "=" + filepath.Join(dir, launcher.SocketHelper)}
			}

			stdout, err := cmd.Output()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != tc.code || len(stdout) != 0 ||
				!bytes.Contains(exit.Stderr, []byte(tc.reason)) {
				t.Errorf(
					"%s %s: got %v, want exit %d, no stdout and %q on stderr",
					tc.name,
					mode,
					err,
					tc.code,
					tc.reason,
				)
			}
		}
	}
}

// TestBinaryHelpers starts the same executable under each name used by the tools.
func TestBinaryHelpers(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher hardens the process on Linux")
	}

	bin := buildLauncher(t)

	for _, tc := range []struct {
		name, kind    string
		args          []string
		input, output string
	}{
		{launcher.HelperOpenTofu, "opentofu", []string{"get", "tool.invalid"}, "", "{\"token\":\"canary\"}\n"},
		{launcher.HelperGit, "git", []string{"get"}, "protocol=https\nhost=tool.invalid\n\n", "username=fixture\npassword=canary\n"},
	} {
		link := filepath.Join(t.TempDir(), tc.name)
		if err := os.Link(bin, link); err != nil {
			t.Fatal(err)
		}

		var stderr bytes.Buffer
		cmd := command(link, tc.args...)
		cmd.Env = []string{launcher.EnvHelperSocket + "=" + helperSocket(t, tc.kind)}
		cmd.Stdin = strings.NewReader(tc.input)
		cmd.Stderr = &stderr

		stdout, err := cmd.Output()
		if err != nil || stderr.Len() != 0 || string(stdout) != tc.output {
			t.Errorf("%s: want the tool's answer on stdout alone and exit 0, got %v", tc.name, err)
		}
	}
}

// helperSocket answers one request for the expected tool and host.
func helperSocket(t *testing.T, kind string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), launcher.SocketHelper)
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	t.Cleanup(func() {
		if closeErr := ln.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		<-done
	})

	go func() {
		defer close(done)
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			t.Error("helper did not connect to its socket")

			return
		}

		want := map[string]string{"kind": kind, "host": "tool.invalid"}
		var req map[string]string
		if decodeErr := json.NewDecoder(conn).Decode(&req); decodeErr != nil || !maps.Equal(req, want) {
			t.Error("unexpected helper request")
		} else if _, writeErr := conn.Write([]byte("{\"username\":\"fixture\",\"token\":\"canary\"}\n")); writeErr != nil {
			t.Error(writeErr)
		}

		if closeErr := conn.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()

	return path
}

// TestBinaryCopy checks that a replacement that fails before it writes a byte
// keeps the first copy, and that a later replacement installs a new file. It
// does not check a failure between the write and the rename.
func TestBinaryCopy(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher hardens the process on Linux")
	}

	bin := buildLauncher(t)
	want, err := fs.ReadFile(os.DirFS(filepath.Dir(bin)), launcher.Binary)
	if err != nil {
		t.Fatal(err)
	}

	dest := t.TempDir()
	if code, stderr := startLauncher(t, bin, nil, "copy", "--dest", dest); code != 0 {
		t.Fatalf("copy: exit %d %s", code, stderr)
	}

	first := checkLauncherCopy(t, dest, want)

	// A nonempty directory blocks removal of the old part even as root.
	part := filepath.Join(dest, "."+launcher.Binary+".tmp")
	if err := os.MkdirAll(filepath.Join(part, "child"), 0o700); err != nil {
		t.Fatal(err)
	}

	code, stderr := startLauncher(t, bin, nil, "copy", "--dest", dest)
	if code != int(launcher.ExitInternal) || !strings.Contains(stderr, "remove an old part") {
		t.Fatalf("blocked copy: exit %d %q, want exit %d at old part removal", code, stderr, launcher.ExitInternal)
	}

	if !os.SameFile(first, checkLauncherCopy(t, dest, want)) {
		t.Fatal("the failed copy replaced the launcher")
	}

	if err := os.Remove(filepath.Join(part, "child")); err != nil {
		t.Fatal(err)
	}

	if code, stderr := startLauncher(t, bin, nil, "copy", "--dest", dest); code != 0 {
		t.Fatalf("copy after the refusal: exit %d %s", code, stderr)
	}

	// A write in place keeps the file, so a running launcher would change.
	if os.SameFile(first, checkLauncherCopy(t, dest, want)) {
		t.Fatal("the copy wrote into the installed launcher, want a new file")
	}
}

func checkLauncherCopy(t *testing.T, dest string, want []byte) os.FileInfo {
	t.Helper()

	path := filepath.Join(dest, launcher.Binary)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != launcher.ModeBinary {
		t.Fatalf("copy = %v, %v; want a regular file with mode 0711", info, err)
	}

	got, err := fs.ReadFile(os.DirFS(dest), launcher.Binary)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(got, want) {
		t.Fatalf("copy differs from the launcher: got %d bytes, want %d", len(got), len(want))
	}

	cmd := command(path, "--help")
	cmd.Env = []string{}

	out, err := cmd.Output()
	if err != nil || string(out) != launcher.Usage() {
		t.Fatalf("copied launcher --help: %v, want exit 0 and the usage text", err)
	}

	return info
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
