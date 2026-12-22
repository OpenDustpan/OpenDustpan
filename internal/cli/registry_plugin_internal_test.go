package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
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
// the code in FAKE_PULUMI_EXIT.
func (r *installRun) fakePulumi(t *testing.T) string {
	t.Helper()

	r.out, r.temp = t.TempDir(), t.TempDir()
	if r.goos == "" {
		r.goos = runtime.GOOS
	}

	t.Setenv("TMPDIR", r.temp)
	t.Setenv("FAKE_PULUMI_OUT", r.out)

	script := `#!/bin/sh
printf '%s\n' "$@" > "$FAKE_PULUMI_OUT/args"
cat "$7" > "$FAKE_PULUMI_OUT/archive"
printf '%s\n' "$7" > "$FAKE_PULUMI_OUT/file"
ls -lL "$7" | cut -c1-10 > "$FAKE_PULUMI_OUT/mode"
ls -ld "$TMPDIR"/opendustpan-plugin-* | cut -c1-10 > "$FAKE_PULUMI_OUT/dirmode"
ls "$TMPDIR"/opendustpan-plugin-* > "$FAKE_PULUMI_OUT/left"
for name in DUSTPAN_ADMIN_TOKEN DUSTPAN_ADMIN_TOKEN_FILE DUSTPAN_KEY_ENCRYPTION_KEY PULUMI_ACCESS_TOKEN PULUMI_HOME; do
  if eval "[ -n \"\${$name+set}\" ]"; then echo "$name"; fi
done > "$FAKE_PULUMI_OUT/names"
echo installed
exit "${FAKE_PULUMI_EXIT:-0}"
`

	path := filepath.Join(t.TempDir(), "pulumi")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}

	return path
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

	return pluginInstallCommand(pluginInstallHost{maxBytes: maxBytes, goos: r.goos}).Run(ctx, all, &r.stdout, &r.stderr)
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

	want := "downloaded plugin acme/payments version 1.0.0 for linux-amd64, sha256 " + archiveSum() + "\nrunning " +
		pulumi + "\n"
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
	t.Setenv("FAKE_PULUMI_EXIT", "7")

	var r installRun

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

// TestRegistryPluginInstall_CleanEnvironment proves that the Pulumi CLI gets
// no variable of the opendustpan command and no other variable with one of its
// tokens, and keeps the rest.
func TestRegistryPluginInstall_CleanEnvironment(t *testing.T) {
	for name, tc := range map[string]struct {
		variable, file, pulumi, want string
	}{
		"the token in PULUMI_ACCESS_TOKEN":        {"test-token", "", "test-token", "PULUMI_HOME\n"},
		"the second token in PULUMI_ACCESS_TOKEN": {"test-token,second-token", "", "second-token", "PULUMI_HOME\n"},
		"the token of the file":                   {"", "test-token\nfile-token\n", "file-token", "PULUMI_HOME\n"},
		"the token of the unused file":            {"test-token", "file-token\n", "file-token", "PULUMI_HOME\n"},
		"another token":                           {"test-token", "", "other", "PULUMI_ACCESS_TOKEN\nPULUMI_HOME\n"},
	} {
		t.Run(name, func(t *testing.T) {
			path := ""

			if tc.file != "" {
				path = filepath.Join(t.TempDir(), "token")
				if err := os.WriteFile(path, []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			t.Setenv("DUSTPAN_ADMIN_TOKEN", tc.variable)
			t.Setenv("DUSTPAN_ADMIN_TOKEN_FILE", path)
			t.Setenv("DUSTPAN_KEY_ENCRYPTION_KEY", "not-a-key")
			t.Setenv("PULUMI_ACCESS_TOKEN", tc.pulumi)
			t.Setenv("PULUMI_HOME", t.TempDir())

			var r installRun

			pulumi := r.fakePulumi(t)
			srv := installServer(t, &r, archiveSum())

			if err := r.run(
				t.Context(),
				srv.URL,
				pulumi,
				maxPluginDownloadBytes,
				"acme/payments",
				"1.0.0",
			); err != nil {
				t.Fatalf("install: %v", err)
			}

			if names := r.read(t, "names"); names != tc.want {
				t.Errorf("the Pulumi CLI got the variables %q, want %q", names, tc.want)
			}
		})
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
		r := installRun{goos: goos}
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
// directory of the run.
func TestNewArchiveFile_StaysInside(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"../archive", "/archive", ".."} {
		if file, err := newArchiveFile(dir, name); err == nil {
			t.Errorf("newArchiveFile(%q) = %s, want an error", name, file.Name())
		}
	}
}
