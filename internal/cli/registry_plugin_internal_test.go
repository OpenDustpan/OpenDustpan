package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/internal/servertext"
	"opendustpan.org/opendustpan/internal/testchild"
)

const (
	installArchive = "archive bytes"
	installRoute   = "/api/dustpan/v1/namespaces/acme/registry/plugins/" +
		"pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz"
)

// installRun is one run of the command against a fake server and a fake Pulumi
// CLI, which writes its arguments, the names of the variables that it got and the mode of the
// archive to files.
type installRun struct {
	requests       atomic.Int64
	out            string
	goos           string
	temp           string
	exit           int
	timeout        time.Duration
	body           string
	stdout, stderr bytes.Buffer
}

// installServer answers the archive with the header sum.
func installServer(t *testing.T, r *installRun, sum string) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.requests.Add(1)

		if req.URL.Path != installRoute || req.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("request = %s, want %s with the token", req.URL.Path, installRoute)
		}

		if sum != "" {
			w.Header().Set(pluginChecksumHeader, sum)
		}

		if _, err := w.Write([]byte(installArchive)); err != nil {
			t.Errorf("write the archive: %v", err)
		}
	}))
	t.Cleanup(srv.Close)

	return srv
}

// fakePulumi writes the fake Pulumi CLI and returns its path. It exits with
// the code r.exit, or runs r.body in place of the end of the script.
func (r *installRun) fakePulumi(t *testing.T) string {
	t.Helper()

	r.out, r.temp = t.TempDir(), t.TempDir()
	if r.goos == "" {
		r.goos = runtime.GOOS
	}

	t.Setenv("TMPDIR", r.temp)

	if r.body == "" {
		r.body = "echo installed\nexit " + strconv.Itoa(r.exit)
	}

	script := "#!/bin/sh\nFAKE_PULUMI_OUT='" + r.out + "'\n" + `printf '%s\n' "$@" > "$FAKE_PULUMI_OUT/args"
cat "$7" > "$FAKE_PULUMI_OUT/archive"
printf '%s\n' "$7" > "$FAKE_PULUMI_OUT/file"
ls -lL "$7" | cut -c1-10 > "$FAKE_PULUMI_OUT/mode"
ls -ld "$TMPDIR"/opendustpan-plugin-* | cut -c1-10 > "$FAKE_PULUMI_OUT/dirmode"
ls "$TMPDIR"/opendustpan-plugin-* > "$FAKE_PULUMI_OUT/left"
for name in DUSTPAN_ADMIN_TOKEN DUSTPAN_ADMIN_TOKEN_FILE DUSTPAN_KEY_ENCRYPTION_KEY PULUMI_ACCESS_TOKEN PULUMI_HOME HTTPS_PROXY; do
  if eval "[ -n \"\${$name+set}\" ]"; then echo "$name"; fi
done > "$FAKE_PULUMI_OUT/names"
` + r.body + "\n"

	dir := t.TempDir()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}

	err = errors.Join(root.WriteFile("pulumi", []byte(script), 0o700), root.Close())
	if err != nil {
		t.Fatal(err)
	}

	return filepath.Join(dir, "pulumi")
}

func (r *installRun) read(t *testing.T, name string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(r.out, filepath.Base(name)))
	if err != nil {
		return ""
	}

	return string(data)
}

func (r *installRun) run(ctx context.Context, server, pulumi string, maxBytes int64, args ...string) error {
	all := append([]string{"--server", server, "--os", "linux", "--arch", "amd64", "--pulumi", pulumi}, args...)

	host := pluginInstallHost{maxBytes: maxBytes, timeout: pluginDownloadTimeout, stop: pulumiStopTimeout, goos: r.goos}
	if r.timeout != 0 {
		host.timeout = r.timeout
	}

	return pluginInstallCommand(host).Run(ctx, all, &r.stdout, &r.stderr)
}

func archiveSum() string {
	sum := sha256.Sum256([]byte(installArchive))

	return hex.EncodeToString(sum[:])
}

// wantNothingLeft fails t when the temporary directory still holds a file.
func (r *installRun) wantNothingLeft(t *testing.T) {
	t.Helper()

	left, err := os.ReadDir(r.temp)
	if err != nil || len(left) != 0 {
		t.Errorf("the temporary directory holds %v, %v; want nothing", left, err)
	}
}

func TestRegistryPluginInstall_Success(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

	var r installRun

	pulumi := r.fakePulumi(t)
	srv := installServer(t, &r, archiveSum())

	if err := r.run(t.Context(), srv.URL, pulumi, maxPluginDownloadBytes, "acme/payments", "1.0.0"); err != nil {
		t.Fatalf("install: %v", err)
	}

	args := strings.Split(r.read(t, "args"), "\n")
	if got := strings.Join(args[:6], " "); got != "plugin install resource payments 1.0.0 --file" {
		t.Errorf("arguments = %q", got)
	}

	if r.read(t, "archive") != installArchive || r.read(t, "mode") != "-rw-------\n" {
		t.Errorf("archive = %q with mode %q, want the bytes and mode 0600", r.read(t, "archive"), r.read(t, "mode"))
	}

	want := "downloaded plugin acme/payments version 1.0.0 for linux-amd64, sha256 " + archiveSum() + "\nrunning \"" +
		pulumi + "\"\n"
	if r.stderr.String() != want || r.stdout.String() != "installed\n" {
		t.Errorf(
			"output = %q and %q, want %q and the output of the Pulumi CLI",
			r.stderr.String(),
			r.stdout.String(),
			want,
		)
	}

	r.wantNothingLeft(t)
}

// TestRegistryPluginInstall_ExitCode proves that the command exits with the
// code of the Pulumi CLI and deletes the archive.
func TestRegistryPluginInstall_ExitCode(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

	var r installRun

	r.exit = 7

	pulumi := r.fakePulumi(t)
	srv := installServer(t, &r, archiveSum())
	err := r.run(t.Context(), srv.URL, pulumi, maxPluginDownloadBytes, "acme/payments", "1.0.0")

	var exit *PulumiExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Errorf("install = %v, want exit code 7", err)
	}

	r.wantNothingLeft(t)
}

// TestRegistryPluginInstall_HostileArgs proves that an argument outside its
// allowlist sends no request and starts no process.
func TestRegistryPluginInstall_HostileArgs(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

	var r installRun

	pulumi := r.fakePulumi(t)
	srv := installServer(t, &r, archiveSum())

	for _, args := range [][]string{
		{"payments", "1.0.0"},
		{"ACME/payments", "1.0.0"},
		{"../payments", "1.0.0"},
		{"acme/../payments", "1.0.0"},
		{"acme/--file", "1.0.0"},
		{"acme/pay;ments", "1.0.0"},
		{"acme/payments\n", "1.0.0"},
		{"acme/pay\x00ments", "1.0.0"},
		{"acme/p\u0430yments", "1.0.0"},
		{"acm\uff45/payments", "1.0.0"},
		{"acme\u2215payments", "1.0.0"},
		{"acme/payments", "1.0.0\n"},
		{"acme/payments", "1.0.0\n--file"},
		{"acme/payments", "1.\u0660.0"},
		{"acme/payments", "1.0.0\x00"},
		{"acme/" + strings.Repeat("a", 65), "1.0.0"},
		{"acme/payments", "latest"},
		{"acme/payments", "1.0.0+build"},
		{"acme/payments", "--file"},
		{"acme/payments", "1.0.0-" + strings.Repeat("a", 64)},
		{"acme/payments"},
		{"acme/payments", "1.0.0", "more"},
		{"--os", "../linux", "acme/payments", "1.0.0"},
		{"--arch", "amd64-x", "acme/payments", "1.0.0"},
		{"--os", "", "acme/payments", "1.0.0"},
		{"--pulumi", "", "acme/payments", "1.0.0"},
	} {
		err := r.run(t.Context(), srv.URL, pulumi, maxPluginDownloadBytes, args...)
		if !errors.Is(err, ErrInventoryArguments) {
			t.Errorf("%q = %v, want ErrInventoryArguments", args, err)
		}
	}

	if r.requests.Load() != 0 || r.read(t, "args") != "" {
		t.Errorf("%d requests, and the Pulumi CLI got %q; want none", r.requests.Load(), r.read(t, "args"))
	}
}

// TestRegistryPluginInstall_ChecksumMismatch proves that the Pulumi CLI does
// not run for an archive that is not the one that the server checked.
func TestRegistryPluginInstall_ChecksumMismatch(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

	for name, sum := range map[string]string{
		"another archive": strings.Repeat("a", 64),
		"no header":       "",
		"not a SHA-256":   "sha256",
		"capitals":        strings.ToUpper(archiveSum()),
	} {
		var r installRun

		pulumi := r.fakePulumi(t)
		srv := installServer(t, &r, sum)

		err := r.run(t.Context(), srv.URL, pulumi, maxPluginDownloadBytes, "acme/payments", "1.0.0")

		const want = "the archive of plugin acme/payments version 1.0.0 for linux-amd64 fails its checksum: " +
			"run opendustpan registry plugin install acme/payments 1.0.0 again"
		if !errors.Is(err, errPluginChecksum) || err.Error() != want {
			t.Errorf("%s: install = %v, want %q", name, err, want)
		}

		if r.read(t, "args") != "" {
			t.Errorf("%s: the Pulumi CLI ran", name)
		}

		r.wantNothingLeft(t)
	}
}

// TestRegistryPluginInstall_NoChecksumReadsNothing proves that the command
// refuses an answer with no checksum before it reads the body: the bound of
// one byte is not the error.
func TestRegistryPluginInstall_NoChecksumReadsNothing(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

	var r installRun

	pulumi := r.fakePulumi(t)
	srv := installServer(t, &r, "")

	err := r.run(t.Context(), srv.URL, pulumi, 1, "acme/payments", "1.0.0")
	if !errors.Is(err, errPluginChecksum) {
		t.Fatalf("install = %v, want errPluginChecksum", err)
	}
}

// TestRegistryPluginInstall_SizeBound proves that the command stops at its
// bound and does not run the Pulumi CLI.
func TestRegistryPluginInstall_SizeBound(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

	for limit, wantErr := range map[int64]bool{
		int64(len(installArchive)) - 1: true, int64(len(installArchive)): false,
	} {
		var r installRun

		pulumi := r.fakePulumi(t)
		srv := installServer(t, &r, archiveSum())

		err := r.run(t.Context(), srv.URL, pulumi, limit, "acme/payments", "1.0.0")
		if errors.Is(err, ErrInventoryTooLarge) != wantErr || (err == nil) == wantErr ||
			(r.read(t, "args") == "") != wantErr {
			t.Errorf("install with a bound of %d bytes = %v, want an error %t", limit, err, wantErr)
		}

		r.wantNothingLeft(t)
	}
}

// zeros is a stream of zero bytes with no end.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)

	return len(p), nil
}

// TestRegistryPluginInstall_LargeArchive proves that an archive above the
// limit of other answers arrives as it is, also when it holds the bytes of the
// token.
func TestRegistryPluginInstall_LargeArchive(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

	const size = servertext.MaxAnswer + 1<<20

	archive := func() io.Reader {
		return io.MultiReader(strings.NewReader("test-token"), io.LimitReader(zeros{}, size))
	}

	hash := sha256.New()
	if _, err := io.Copy(hash, archive()); err != nil {
		t.Fatal(err)
	}

	sum := hex.EncodeToString(hash.Sum(nil))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(pluginChecksumHeader, sum)

		if _, err := io.Copy(w, archive()); err != nil {
			t.Errorf("write the archive: %v", err)
		}
	}))
	t.Cleanup(srv.Close)

	var r installRun

	pulumi := r.fakePulumi(t)
	if err := r.run(t.Context(), srv.URL, pulumi, maxPluginDownloadBytes, "acme/payments", "1.0.0"); err != nil {
		t.Fatal(err)
	}

	if got := sha256.Sum256([]byte(r.read(t, "archive"))); hex.EncodeToString(got[:]) != sum {
		t.Error("the Pulumi CLI got another archive")
	}
}

// TestRegistryPluginInstall_CleanEnvironment proves that the Pulumi CLI gets
// no variable outside the list. It proves that the command refuses a variable
// of the list that holds a token of the command, and does not print the value.
func TestRegistryPluginInstall_CleanEnvironment(t *testing.T) {
	for name, tc := range map[string]struct {
		variable, dev, file, dir string
		refused                  bool
	}{
		"the token in a path":          {"test-token", "", "", "/a/test-token/b", true},
		"the second token":             {"test-token,second-token", "", "", "second-token", true},
		"the token of dev":             {"test-token", "dev-token", "", "/a/dev-token", true},
		"the token of the file":        {"", "", "test-token\nfile-token\n", "file-token", true},
		"the token of the unused file": {"test-token", "", "file-token\n", "file-token", true},
		"no token":                     {"test-token", "", "", "/a/other", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ADMIN_TOKEN", tc.variable)
			t.Setenv("DUSTPAN_DEV_ADMIN_TOKEN", tc.dev)
			t.Setenv("DUSTPAN_ADMIN_TOKEN_FILE", writeTokenFile(t, tc.file))
			t.Setenv("DUSTPAN_KEY_ENCRYPTION_KEY", "not-a-key")
			t.Setenv("PULUMI_ACCESS_TOKEN", "a-pulumi-token")
			t.Setenv("PULUMI_HOME", tc.dir)
			t.Setenv("HTTPS_PROXY", fakecred.URL("http", "claim", "other", "127.0.0.1:3128", ""))

			var r installRun

			pulumi := r.fakePulumi(t)
			srv := installServer(t, &r, archiveSum())

			err := r.run(t.Context(), srv.URL, pulumi, maxPluginDownloadBytes, "acme/payments", "1.0.0")

			if !tc.refused {
				if names := r.read(t, "names"); err != nil || names != "PULUMI_HOME\n" {
					t.Errorf("install = %v, and the Pulumi CLI got the variables %q, want PULUMI_HOME", err, names)
				}

				return
			}

			wantVariableRefused(t, err, tc.dir)

			if r.requests.Load() != 0 || r.read(t, "args") != "" {
				t.Errorf("%d requests, and the Pulumi CLI got %q; want none", r.requests.Load(), r.read(t, "args"))
			}
		})
	}
}

// writeTokenFile writes a token file and returns its path, or no path for no
// content.
func writeTokenFile(t *testing.T, content string) string {
	t.Helper()

	if content == "" {
		return ""
	}

	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

// wantVariableRefused fails t unless err refuses PULUMI_HOME by its name and
// does not hold value.
func wantVariableRefused(t *testing.T, err error, value string) {
	t.Helper()

	if err == nil {
		t.Fatal("install = nil, want a refusal of the variable")
	}

	if text := err.Error(); !errors.Is(err, errEnvToken) || !strings.Contains(text, "PULUMI_HOME holds") ||
		strings.Contains(text, value) {
		t.Errorf("install = %v, want errEnvToken with the name and not the value", err)
	}
}

// TestCheckNoToken proves the check for each variable of the list.
func TestCheckNoToken(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"PATH", "HOME", "TMPDIR", "PULUMI_HOME"} {
		err := checkNoToken([]string{"FIRST=a", name + "=/x/a-token"}, []string{"", " a-token "})
		if err == nil || !errors.Is(err, errEnvToken) || !strings.HasPrefix(err.Error(), name+" ") {
			t.Errorf("%s = %v, want errEnvToken with the name", name, err)
		}
	}

	if err := checkNoToken([]string{"PATH=/bin"}, []string{"", " "}); err != nil {
		t.Errorf("no token = %v, want nil", err)
	}
}

func TestPulumiEnvRotatedFile(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")
	t.Setenv("DUSTPAN_DEV_ADMIN_TOKEN", "")
	t.Setenv("DUSTPAN_ADMIN_TOKEN_FILE", writeTokenFile(t, "before-rotation"))
	t.Setenv("PULUMI_HOME", "/a/before-rotation/b")

	token, err := inventoryToken(t.Context(), pluginInstallName)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("DUSTPAN_ADMIN_TOKEN_FILE", writeTokenFile(t, "after-rotation"))

	vars, err := pulumiEnv(token)
	if !errors.Is(err, errEnvToken) || vars != nil || strings.Contains(err.Error(), token) {
		t.Fatal("expected a refusal without the original token")
	}
}

// TestPulumiEnv_FixedList proves that the environment holds the variables of
// the docs page and no other one.
func TestPulumiEnv_FixedList(t *testing.T) {
	t.Setenv("DUSTPAN_SERVER", "a value")

	want := []string{
		"PATH", "HOME", "TMPDIR", "PULUMI_HOME", "PULUMI_SKIP_UPDATE_CHECK",
	}
	for _, name := range want {
		t.Setenv(name, "a value")
	}

	for _, name := range []string{
		"PULUMI_ACCESS_TOKEN", "AWS_SECRET_ACCESS_KEY", "LD_PRELOAD",
		"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy",
		"SSL_CERT_FILE", "SSL_CERT_DIR",
	} {
		t.Setenv(name, "a value")
	}

	vars, err := pulumiEnv("test-token")
	if err != nil {
		t.Fatal(err)
	}

	got := make([]string, 0, len(vars))

	for _, v := range vars {
		name, _, _ := strings.Cut(v, "=")
		got = append(got, name)
	}

	if !slices.Equal(got, want) {
		t.Errorf("variables = %q, want %q", got, want)
	}

	page, err := os.ReadFile("../../docs/registry/pulumi-plugins.md")
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range want {
		if !strings.Contains(string(page), "| `"+name+"`") && !strings.Contains(string(page), ", `"+name+"`") {
			t.Errorf("the docs page does not name %s", name)
		}
	}
}

// proxyChildEnv marks the child process of TestRegistryPluginInstall_ProxyPassword.
const proxyChildEnv = "DUSTPAN_TEST_PLUGIN_PROXY_CHILD"

// TestRegistryPluginInstall_ProxyPassword proves that a failed download through
// a proxy does not print the password of the proxy. net/http reads the proxy
// variables one time in a process, so each case runs in a child process.
func TestRegistryPluginInstall_ProxyPassword(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

	const password = "proxy-password-0123456789"

	if os.Getenv(proxyChildEnv) != "" {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://dustpan.invalid", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}

		proxy, err := http.ProxyFromEnvironment(req)
		t.Logf("uses the proxy: %t, error: %t", proxy != nil, err != nil)

		var r installRun

		pulumi := r.fakePulumi(t)
		// The error goes to the output of the child, which the parent reads.
		t.Fatalf("install: %v; %s", r.run(t.Context(), "https://dustpan.invalid", pulumi, 1, "acme/payments", "1.0.0"),
			r.stderr.String())
	}

	refuses := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	t.Cleanup(refuses.Close)

	host := strings.TrimPrefix(refuses.URL, "http://")

	for name, address := range map[string]string{
		// net/http ignores this address and connects with no proxy.
		"an address with a bad % code": fakecred.URL("http", "claim", password+"%zz", host, ""),
		"a proxy that refuses":         fakecred.URL("http", "claim", password, host, ""),
		"a proxy that is not TLS":      fakecred.URL("https", "claim", password, host, ""),
		"an address with no proxy":     fakecred.URL("http", "claim", password, "127.0.0.1:1", ""),
	} {
		out, err := testchild.Run(t, "^TestRegistryPluginInstall_ProxyPassword$",
			proxyChildEnv+"=1", "HTTPS_PROXY="+address, "NO_PROXY=")
		if err == nil || !strings.Contains(out, "download plugin acme/payments") {
			t.Errorf("%s: the child did not fail at the download: %v", name, err)
		}

		// The docs page says that a bad % code gives a direct connection.
		direct := strings.Contains(out, "uses the proxy: false, error: false")
		if direct != strings.Contains(address, "%zz") {
			t.Errorf("%s: a connection with no proxy = %t", name, direct)
		}

		if strings.Contains(out, password) {
			t.Errorf("%s: the output holds the password of the proxy", name)
		}
	}
}

// TestRegistryPluginInstall_DownloadStops proves that a server that sends no
// answer stops the command at its time limit and at a cancel, and that the
// Pulumi CLI does not run.
func TestRegistryPluginInstall_DownloadStops(t *testing.T) {
	for name, tc := range map[string]struct {
		timeout time.Duration
		cancel  bool
		want    error
	}{
		"the time limit": {50 * time.Millisecond, false, context.DeadlineExceeded},
		"a cancel":       {0, true, context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var r installRun

			r.timeout = tc.timeout
			pulumi := r.fakePulumi(t)
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
				if tc.cancel {
					cancel()
				}

				<-req.Context().Done()
			}))
			t.Cleanup(srv.Close)

			err := r.run(ctx, srv.URL, pulumi, maxPluginDownloadBytes, "acme/payments", "1.0.0")
			if !errors.Is(err, tc.want) || r.read(t, "args") != "" {
				t.Errorf("install = %v, want %v and no run of the Pulumi CLI", err, tc.want)
			}

			r.wantNothingLeft(t)
		})
	}
}

// runAndCancel runs the command and cancels it after the fake Pulumi CLI wrote
// its line "started".
func (r *installRun) runAndCancel(t *testing.T, stop time.Duration) error {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	pulumi := r.fakePulumi(t)
	srv := installServer(t, r, archiveSum())

	reader, writer := io.Pipe()

	go func() {
		// The first line of the output says that the trap is set.
		if _, err := io.ReadFull(reader, make([]byte, len("started\n"))); err == nil {
			cancel()
		}

		if err := reader.Close(); err != nil {
			t.Errorf("close the output: %v", err)
		}
	}()

	host := pluginInstallHost{
		maxBytes: maxPluginDownloadBytes,
		timeout:  pluginDownloadTimeout,
		stop:     stop,
		goos:     r.goos,
	}
	err := pluginInstallCommand(host).Run(ctx, []string{
		"--server", srv.URL, "--os", "linux", "--arch", "amd64", "--pulumi", pulumi, "acme/payments", "1.0.0",
	}, writer, &r.stderr)

	if closeErr := writer.Close(); closeErr != nil {
		t.Errorf("close the output: %v", closeErr)
	}

	return err
}

// TestRegistryPluginInstall_CancelInterruptsPulumi proves that a cancel sends
// an interrupt to the Pulumi CLI, and that the command deletes the archive.
func TestRegistryPluginInstall_CancelInterruptsPulumi(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

	var r installRun

	r.body = `trap 'echo cleaned > "$FAKE_PULUMI_OUT/interrupted"; exit 130' INT
echo started
n=0
while [ "$n" -lt 600 ]; do sleep 0.1; n=$((n+1)); done`
	err := r.runAndCancel(t, pulumiStopTimeout)

	var exit *PulumiExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 130 || r.read(t, "interrupted") != "cleaned\n" {
		t.Errorf("install = %v, want the exit code 130 of a Pulumi CLI that cleaned up", err)
	}

	r.wantNothingLeft(t)
}

// TestRegistryPluginInstall_CancelKillsPulumi proves that the command kills a
// Pulumi CLI that ignores the interrupt, and deletes the archive.
func TestRegistryPluginInstall_CancelKillsPulumi(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

	var r installRun

	r.body = "trap '' INT\necho started\nexec sleep 60"

	err := r.runAndCancel(t, 50*time.Millisecond)

	var exit *exec.ExitError
	if err == nil || !errors.As(err, &exit) || !strings.Contains(err.Error(), "killed") {
		t.Errorf("install = %v, want a killed Pulumi CLI", err)
	}

	r.wantNothingLeft(t)
}

// TestRegistryPluginInstall_HiddenCharacterInPath proves that the printed path
// shows a hidden character of the program.
func TestRegistryPluginInstall_HiddenCharacterInPath(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

	var r installRun

	const name = "pul\u200bumi\x1b[2K"

	hidden := filepath.Join(t.TempDir(), name)
	if err := os.Rename(r.fakePulumi(t), hidden); err != nil {
		t.Fatal(err)
	}

	srv := installServer(t, &r, archiveSum())
	if err := r.run(t.Context(), srv.URL, hidden, maxPluginDownloadBytes, "acme/payments", "1.0.0"); err != nil {
		t.Fatalf("install: %v", err)
	}

	if !strings.Contains(r.stderr.String(), `pul\u200bumi\x1b[2K"`) {
		t.Errorf("output = %q, want the hidden characters in their quoted form", r.stderr.String())
	}
}

// TestRegistryPluginInstall_ArchiveCannotBeSwapped reads the temporary
// directory while the Pulumi CLI runs. On Linux no path names the archive. On
// macOS only its owner can open the directory.
func TestRegistryPluginInstall_ArchiveCannotBeSwapped(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

	for goos, left := range map[string]string{
		"linux":  "",
		"darwin": "pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz\n",
	} {
		var r installRun

		r.goos = goos
		pulumi := r.fakePulumi(t)
		srv := installServer(t, &r, archiveSum())

		if err := r.run(t.Context(), srv.URL, pulumi, maxPluginDownloadBytes, "acme/payments", "1.0.0"); err != nil {
			t.Fatalf("%s: install: %v", goos, err)
		}

		if got := r.read(t, "left"); got != left || r.read(t, "archive") != installArchive {
			t.Errorf("%s: the directory holds %q and the CLI read %q", goos, got, r.read(t, "archive"))
		}

		if dir, file := r.read(t, "dirmode"), r.read(t, "mode"); dir != "drwx------\n" || file != "-rw-------\n" {
			t.Errorf("%s: directory mode %q and file mode %q, want 0700 and 0600", goos, dir, file)
		}

		if got := r.read(t, "file"); (got == "/dev/fd/3\n") != (goos == "linux") {
			t.Errorf("%s: --file %q", goos, got)
		}
	}
}

// TestPulumiPath proves which program a name selects. A name without a
// separator never selects a program of the current directory, through no form
// of a PATH entry.
func TestPulumiPath(t *testing.T) {
	var r installRun

	program := r.fakePulumi(t)
	dir := filepath.Dir(program)

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}

	parent, base := filepath.Dir(dir), filepath.Base(dir)

	for name, tc := range map[string]struct {
		cwd, path, godebug, name string
		want                     string
	}{
		"a full PATH entry":                  {parent, dir, "", "pulumi", program},
		"a dot in PATH":                      {dir, ".", "", "pulumi", ""},
		"an empty PATH entry":                {dir, ":/nowhere", "", "pulumi", ""},
		"a relative PATH entry":              {parent, base, "", "pulumi", ""},
		"a dot with the Go check off":        {dir, ".", "execerrdot=0", "pulumi", ""},
		"a relative entry, Go check off":     {parent, base, "execerrdot=0", "pulumi", ""},
		"the current directory in full":      {dir, dir, "", "pulumi", ""},
		"a link to the current directory":    {dir, link, "", "pulumi", ""},
		"an explicit relative path":          {parent, "", "", base + "/pulumi", program},
		"an explicit path in this directory": {dir, "", "", "./pulumi", program},
		"an explicit full path":              {parent, "", "", program, program},
		"an explicit path to no program":     {parent, "", "", "./nothing", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(tc.cwd)
			t.Setenv("PATH", tc.path)
			t.Setenv("GODEBUG", tc.godebug)

			got, err := pulumiPath(tc.name)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Errorf("pulumiPath(%q) = %q, %v; want %q", tc.name, got, err, tc.want)
			}
		})
	}
}

// TestRegistryPluginInstall_NoRedirect proves that the token does not follow a
// redirect.
func TestRegistryPluginInstall_NoRedirect(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

	var r installRun

	pulumi := r.fakePulumi(t)
	target := installServer(t, &r, archiveSum())
	srv := httptest.NewServer(http.RedirectHandler(target.URL+installRoute, http.StatusFound))
	t.Cleanup(srv.Close)

	err := r.run(t.Context(), srv.URL, pulumi, maxPluginDownloadBytes, "acme/payments", "1.0.0")
	if !errors.Is(err, ErrInventoryRequest) || r.requests.Load() != 0 || r.read(t, "args") != "" {
		t.Errorf("install over a redirect = %v with %d requests at the target", err, r.requests.Load())
	}
}

// TestNewArchiveFile_StaysInside proves that no name makes a file outside the
// directory of the run, and that the command does not write to a file or a link
// that is there already.
func TestNewArchiveFile_StaysInside(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "run")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(path, "present"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("present", filepath.Join(path, "link")); err != nil {
		t.Fatal(err)
	}

	dir, err := openArchiveDir(path, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"../archive", "/archive", "..", "present", "link"} {
		if file, err := newArchiveFile(dir.root, name); err == nil {
			t.Errorf("newArchiveFile(%q) = %s, want an error", name, file.Name())
		}
	}

	if err := dir.root.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestOpenArchiveDir proves that the command uses only a directory of its user
// that nobody else can open, also through a link that replaced the new one.
func TestOpenArchiveDir(t *testing.T) {
	t.Parallel()

	base := t.TempDir()

	for name, mode := range map[string]os.FileMode{"own": 0o700, "open": 0o777, "group": 0o750} {
		path := filepath.Join(base, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Symlink("open", filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		uid  int
		ok   bool
	}{
		{"own", os.Geteuid(), true},
		{"own", os.Geteuid() + 1, false},
		{"open", os.Geteuid(), false},
		{"group", os.Geteuid(), false},
		{"link", os.Geteuid(), false},
	} {
		dir, err := openArchiveDir(filepath.Join(base, tc.name), tc.uid)
		if tc.ok != (err == nil) || !tc.ok && !errors.Is(err, errArchiveDir) {
			t.Errorf("openArchiveDir(%s, %d) = %v, want ok %t", tc.name, tc.uid, err, tc.ok)
		}

		if err != nil {
			continue
		}

		if err := dir.root.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// openTestArchive makes the archive directory path with the file "archive".
func openTestArchive(t *testing.T, path string) (*archiveDir, *os.File) {
	t.Helper()

	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}

	dir, err := openArchiveDir(path, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}

	file, err := newArchiveFile(dir.root, "archive")
	if err != nil {
		t.Fatal(err)
	}

	return dir, file
}

// TestArchiveDir_AnotherDirectoryAtThePath proves that the command deletes its
// archive through the open directory: a directory that replaced it at the
// path keeps its file.
func TestArchiveDir_AnotherDirectoryAtThePath(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	path := filepath.Join(base, "run")
	dir, file := openTestArchive(t, path)

	moved := filepath.Join(base, "moved")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}

	other := filepath.Join(path, "archive")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := dir.archiveArgument(file, "archive", linuxOS); err != nil {
		t.Errorf("archive argument: %v", err)
	}

	if _, err := os.Stat(filepath.Join(moved, "archive")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the name of the archive after the check: %v, want none", err)
	}

	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	if err := dir.remove("archive"); err == nil {
		t.Error("remove = nil, want an error for the directory that is not empty")
	}

	if _, err := os.Stat(other); err != nil {
		t.Errorf("the file of the other directory: %v", err)
	}

	if left, err := os.ReadDir(moved); err != nil || len(left) != 0 {
		t.Errorf("the directory of the run holds %v, %v; want nothing", left, err)
	}
}

// TestArchiveDir_RemoveKeepsAFile proves that the command deletes no file and no
// link that replaced its directory.
func TestArchiveDir_RemoveKeepsAFile(t *testing.T) {
	t.Parallel()

	for name, replace := range map[string]func(path string) error{
		"a file": func(path string) error { return os.WriteFile(path, nil, 0o600) },
		"a link": func(path string) error { return os.Symlink("nothing", path) },
	} {
		base := t.TempDir()
		path := filepath.Join(base, "run")

		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}

		dir, err := openArchiveDir(path, os.Geteuid())
		if err != nil {
			t.Fatal(err)
		}

		if err := os.Rename(path, filepath.Join(base, "moved")); err != nil {
			t.Fatal(err)
		}

		if err := replace(path); err != nil {
			t.Fatal(err)
		}

		if err := dir.remove("archive"); err == nil {
			t.Errorf("%s: remove = nil, want an error", name)
		}

		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s at the path of the directory: %v, want it kept", name, err)
		}
	}
}
