package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

const (
	// pluginInstallName is the name of the command in its messages.
	pluginInstallName = "registry plugin install"
	// maxPluginDownloadBytes bounds the archive that the command downloads. It
	// is the largest archive that a server accepts by default.
	maxPluginDownloadBytes = 512 << 20
	// pluginDownloadTimeout bounds the download.
	pluginDownloadTimeout = 10 * time.Minute
	// pluginChecksumHeader holds the SHA-256 that the server checked.
	pluginChecksumHeader = "X-Dustpan-Archive-Sha256"
	// dustpanVarPrefix starts each variable of the opendustpan command.
	dustpanVarPrefix = "DUSTPAN_"
	// maxPluginVersionBytes bounds the version in a request.
	maxPluginVersionBytes = 64
)

var (
	// errPluginChecksum reports an archive that is not the one that the server
	// checked.
	errPluginChecksum = errors.New("fails its checksum")
	// platformPartRE is the allowlist of --os and --arch.
	platformPartRE = regexp.MustCompile(`^[a-z0-9]{1,32}$`)
	// pluginChecksumRE is the form of the checksum header.
	pluginChecksumRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// PulumiExitError reports a Pulumi CLI that failed. The opendustpan command
// exits with the same code.
type PulumiExitError struct{ code int }

// Error names the exit code.
func (e *PulumiExitError) Error() string {
	return fmt.Sprintf("the Pulumi CLI failed with exit code %d: read its output above", e.code)
}

// ExitCode returns the exit code of the Pulumi CLI.
func (e *PulumiExitError) ExitCode() int { return e.code }

// RegistryPluginInstallCommand returns the command that downloads a private
// Pulumi plugin with the access token, checks its SHA-256 and installs it with
// the local Pulumi CLI.
func RegistryPluginInstallCommand() Command {
	return pluginInstallCommand(maxPluginDownloadBytes)
}

func pluginInstallCommand(maxBytes int64) Command {
	return Command{
		Path:     strings.Fields(pluginInstallName),
		Synopsis: "Download a private Pulumi plugin and install it with the Pulumi CLI.",
		Settings: SettingsFor("server", "ca-file", "allow-tls12"),
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
			var f pluginInstallFlags
			if err := f.parse(args, stderr); err != nil {
				return err
			}

			return f.run(ctx, maxBytes, stdout, stderr)
		},
	}
}

// pluginInstallFlags holds the arguments of one run.
type pluginInstallFlags struct {
	serverFlags

	goos, arch, pulumi string
	plugin             registry.Address
	version            string
}

// parse reads the arguments and checks each one with its allowlist, before the
// command sends a request or starts a process.
func (f *pluginInstallFlags) parse(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet(pluginInstallName, flag.ContinueOnError)
	fs.SetOutput(stderr)

	if err := f.register(fs); err != nil {
		return fmt.Errorf("read settings: %w", err)
	}

	fs.StringVar(&f.goos, "os", runtime.GOOS, "Operating system of the archive")
	fs.StringVar(&f.arch, "arch", runtime.GOARCH, "Architecture of the archive")
	fs.StringVar(&f.pulumi, "pulumi", "pulumi", "Pulumi CLI to run: a name in PATH or a file path")

	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	const operands = 2
	if fs.NArg() != operands {
		return argumentError(pluginInstallName, "a plugin and a version", "<namespace>/<name> <version>")
	}

	ns, name, _ := strings.Cut(fs.Arg(0), "/")
	f.plugin = registry.Address{Namespace: namespace.Name(ns), Kind: registry.KindPlugin, Name: name, System: ""}
	f.version = fs.Arg(1)

	return f.check()
}

// check refuses an argument outside its allowlist.
func (f *pluginInstallFlags) check() error {
	switch {
	case f.plugin.Validate() != nil:
		return argumentError(pluginInstallName, "a plugin such as acme/payments", "<namespace>/<name> <version>")
	case registry.ValidateVersion(f.version) != nil || len(f.version) > maxPluginVersionBytes:
		return argumentError(pluginInstallName, "an exact version such as 1.0.0", "<namespace>/<name> <version>")
	case !platformPartRE.MatchString(f.goos) || !platformPartRE.MatchString(f.arch):
		return argumentError(pluginInstallName, "an --os and an --arch such as linux and amd64", "--help")
	case f.pulumi == "":
		return argumentError(pluginInstallName, "the Pulumi CLI in --pulumi", "--help")
	default:
		return nil
	}
}

// label names the plugin, the version and the platform of the run.
func (f *pluginInstallFlags) label() string {
	return fmt.Sprintf(
		"plugin %s/%s version %s for %s-%s",
		f.plugin.Namespace,
		f.plugin.Name,
		f.version,
		f.goos,
		f.arch,
	)
}

// again is the command that a message tells the person to run.
func (f *pluginInstallFlags) again() string {
	return fmt.Sprintf(
		"run opendustpan %s %s/%s %s again",
		pluginInstallName,
		f.plugin.Namespace,
		f.plugin.Name,
		f.version,
	)
}

func (f *pluginInstallFlags) run(ctx context.Context, maxBytes int64, stdout, stderr io.Writer) (err error) {
	pulumi, err := exec.LookPath(f.pulumi)
	if err != nil {
		return fmt.Errorf("find the Pulumi CLI: %w: install it or set --pulumi, then %s", err, f.again())
	}

	server, err := f.checkServer(pluginInstallName)
	if err != nil {
		return err
	}

	token, err := inventoryToken(pluginInstallName)
	if err != nil {
		return err
	}

	// MkdirTemp makes a new directory that only this user can open, so no other
	// user can replace the archive between the check and the install.
	dir, err := os.MkdirTemp("", "opendustpan-plugin-")
	if err != nil {
		return fmt.Errorf("make a directory for the archive: %w", err)
	}

	defer func() {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("delete the downloaded archive: %w", removeErr))
		}
	}()

	conn := inventoryConn{server: server, caFile: f.caFile, allowTLS12: f.allowTLS12, token: token}

	sum, err := f.download(ctx, conn, dir, maxBytes)
	if err != nil {
		return err
	}

	if err := writeLine(stderr, pluginInstallName, "downloaded %s, sha256 %s\n", f.label(), sum); err != nil {
		return err
	}

	return f.install(ctx, pulumi, filepath.Join(dir, f.archiveName()), stdout, stderr)
}

// archiveName is the file name of the archive.
func (f *pluginInstallFlags) archiveName() string {
	return registry.PluginArchiveName(f.plugin.Name, f.version, f.goos+"_"+f.arch)
}

// download saves the archive in dir and returns its SHA-256. It
// returns an error for an archive that does not have the SHA-256 that the
// server checked.
func (f *pluginInstallFlags) download(
	ctx context.Context, conn inventoryConn, dir string, maxBytes int64,
) (string, error) {
	client, err := inventoryHTTPClient(conn.caFile, f.again(), conn.allowTLS12)
	if err != nil {
		return "", err
	}

	client.Timeout = pluginDownloadTimeout
	// Defense in depth: do not send the token to another route or host through
	// a redirect.
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }

	route := inventoryPath("namespaces", f.plugin.Namespace.String(), "registry", "plugins", f.archiveName())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(conn.server, "/")+route, http.NoBody)
	if err != nil {
		return "", f.requestError(err)
	}

	req.Header.Set("Authorization", "Bearer "+conn.token)
	req.Close = true

	resp, err := client.Do(req)
	if err != nil {
		return "", f.requestError(err)
	}

	sum, err := f.save(resp, dir, maxBytes)

	if closeErr := resp.Body.Close(); err == nil && closeErr != nil {
		err = f.requestError(closeErr)
	}

	return sum, err
}

func (f *pluginInstallFlags) requestError(err error) error {
	return fmt.Errorf("%w: download %s: %w: check --server and %s", ErrInventoryRequest, f.label(), err, f.again())
}

// save writes the body of resp to a new file in dir, at most maxBytes, and
// compares its SHA-256 with the header.
func (f *pluginInstallFlags) save(resp *http.Response, dir string, maxBytes int64) (string, error) {
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: download %s: %s", ErrInventoryRequest, f.label(),
			inventoryAnswerText(resp.StatusCode, decodeInventoryError(resp), pluginInstallName))
	}

	want := resp.Header.Get(pluginChecksumHeader)
	if !pluginChecksumRE.MatchString(want) {
		return "", f.checksumError()
	}

	file, err := newArchiveFile(dir, f.archiveName())
	if err != nil {
		return "", err
	}

	hash := sha256.New()
	// One byte more than the bound tells an archive that is too large.
	n, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(resp.Body, maxBytes+1))

	if closeErr := file.Close(); err == nil {
		err = closeErr
	}

	switch {
	case err != nil:
		return "", f.requestError(err)
	case n > maxBytes:
		return "", fmt.Errorf("%w: download %s: over %d bytes", ErrInventoryTooLarge, f.label(), maxBytes)
	}

	sum := hex.EncodeToString(hash.Sum(nil))
	if sum != want {
		return "", f.checksumError()
	}

	return sum, nil
}

// newArchiveFile makes the file name in dir, which only this user can read.
// Defense in depth: the allowlists of the arguments refuse a path in name. The
// root stays so that no name can make a file outside dir.
func newArchiveFile(dir, name string) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open the archive directory: %w", err)
	}

	const ownerOnly = 0o600

	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, ownerOnly)
	if closeErr := root.Close(); err == nil && closeErr != nil {
		err = errors.Join(closeErr, file.Close())
	}

	if err != nil {
		return nil, fmt.Errorf("make the archive file: %w", err)
	}

	return file, nil
}

func (f *pluginInstallFlags) checksumError() error {
	return fmt.Errorf("the archive of %s %w: %s", f.label(), errPluginChecksum, f.again())
}

// install runs the Pulumi CLI at pulumi with an argument list, never a shell.
func (f *pluginInstallFlags) install(ctx context.Context, pulumi, path string, stdout, stderr io.Writer) error {
	args := []string{"plugin", "install", "resource", f.plugin.Name, f.version, "--file", path}
	cmd := exec.CommandContext(ctx, pulumi, args...) //nolint:gosec // G204: the person names the program, and the arguments pass allowlists. No shell runs.
	cmd.Env = withoutDustpanVars(os.Environ())
	cmd.Stdout, cmd.Stderr = stdout, stderr

	err := cmd.Run()

	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return &PulumiExitError{code: exit.ExitCode()}
	}

	if err != nil {
		return fmt.Errorf("run the Pulumi CLI: %w", err)
	}

	return nil
}

// withoutDustpanVars returns vars without each variable of the opendustpan
// command: one of them holds the access token, and another one can hold the
// key-encryption key. The Pulumi CLI needs none of them.
func withoutDustpanVars(vars []string) []string {
	out := make([]string, 0, len(vars))

	for _, v := range vars {
		if !strings.HasPrefix(v, dustpanVarPrefix) {
			out = append(out, v)
		}
	}

	return out
}
