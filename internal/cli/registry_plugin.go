package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"opendustpan.org/opendustpan/internal/servertext"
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
	// pulumiStopTimeout is the time that the Pulumi CLI has to end after an
	// interrupt, before the command kills it.
	pulumiStopTimeout = 10 * time.Second
	// pulumiArchiveFD is the first descriptor of exec.Cmd.ExtraFiles in the
	// child process, as a path that the Pulumi CLI opens.
	pulumiArchiveFD = "/dev/fd/3"
	// linuxOS is the runtime.GOOS value of Linux.
	linuxOS = "linux"
)

var (
	// errPluginChecksum reports an archive that is not the one that the server
	// checked.
	errPluginChecksum = errors.New("fails its checksum")
	// errPulumiPath reports a Pulumi CLI that PATH finds in the current
	// directory or at a relative path.
	errPulumiPath = errors.New("PATH finds it in the current directory or at a relative path")
	// errEnvToken reports a variable for the Pulumi CLI that holds a token.
	errEnvToken = errors.New("holds an access token of this command: change the variable")
	// errArchiveDir reports an archive directory that is not the new one of
	// this user.
	errArchiveDir = errors.New("the archive directory is not a directory that only this user can open")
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
	return pluginInstallCommand(pluginInstallHost{
		maxBytes: maxPluginDownloadBytes, timeout: pluginDownloadTimeout, stop: pulumiStopTimeout, goos: runtime.GOOS,
	})
}

// pluginInstallHost holds the bounds of the download and of the stop, and the operating system
// that runs the command.
type pluginInstallHost struct {
	maxBytes int64
	timeout  time.Duration
	stop     time.Duration
	goos     string
}

func pluginInstallCommand(host pluginInstallHost) Command {
	return Command{
		Path:     strings.Fields(pluginInstallName),
		Synopsis: "Download a private Pulumi plugin and install it with the Pulumi CLI.",
		Settings: SettingsFor("server", "ca-file", "allow-tls12"),
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
			var f pluginInstallFlags
			if err := f.parse(args, stderr); err != nil {
				return err
			}

			return f.run(ctx, host, stdout, stderr)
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
	flags := flag.NewFlagSet(pluginInstallName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { PrintUsage(flags, RegistryPluginInstallCommand().Settings) }

	if err := f.register(flags); err != nil {
		return fmt.Errorf("read settings: %w", err)
	}

	flags.StringVar(&f.goos, "os", runtime.GOOS, "Operating system of the archive")
	flags.StringVar(&f.arch, "arch", runtime.GOARCH, "Architecture of the archive")
	flags.StringVar(&f.pulumi, "pulumi", "pulumi", "Pulumi CLI to run: a name in PATH or a file path")

	if err := Parse(flags, args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	const operands = 2
	if flags.NArg() != operands {
		return argumentError(pluginInstallName, "a plugin and a version", "<namespace>/<name> <version>")
	}

	ns, name, _ := strings.Cut(flags.Arg(0), "/")
	f.plugin = registry.Address{Namespace: namespace.Name(ns), Kind: registry.KindPlugin, Name: name, System: ""}
	f.version = flags.Arg(1)

	return f.check()
}

// check refuses an argument outside its allowlist.
func (f *pluginInstallFlags) check() error {
	switch {
	case f.plugin.Validate() != nil:
		return argumentError(pluginInstallName, "a plugin such as acme/payments", "<namespace>/<name> <version>")
	case registry.ValidateVersion(f.version) != nil:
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

func (f *pluginInstallFlags) run(
	ctx context.Context, host pluginInstallHost, stdout, stderr io.Writer,
) error {
	pulumi, err := pulumiPath(f.pulumi)
	if err != nil {
		return fmt.Errorf("find the Pulumi CLI: %w: set --pulumi to its full path, then %s", err, f.again())
	}

	server, err := f.checkServer(pluginInstallName)
	if err != nil {
		return err
	}

	token, err := inventoryToken(ctx, pluginInstallName)
	if err != nil {
		return err
	}

	env, err := pulumiEnv(token)
	if err != nil {
		return fmt.Errorf("make the environment of the Pulumi CLI: %w: %s", err, f.again())
	}

	conn := inventoryConn{server: server, caFile: f.caFile, allowTLS12: f.allowTLS12, token: token}
	child := pulumiRun{program: pulumi, archive: "", file: nil, env: env, stop: host.stop}

	return f.downloadAndInstall(ctx, conn, host, child, commandOutput{stdout: stdout, stderr: stderr})
}

// commandOutput is the output of the command.
type commandOutput struct{ stdout, stderr io.Writer }

// downloadAndInstall downloads the archive to a new directory, gives it to the
// Pulumi CLI of child and deletes the directory.
func (f *pluginInstallFlags) downloadAndInstall(
	ctx context.Context, conn inventoryConn, host pluginInstallHost, child pulumiRun, out commandOutput,
) (err error) {
	dir, err := newArchiveDir()
	if err != nil {
		return err
	}

	defer func() {
		if removeErr := dir.remove(f.archiveName()); removeErr != nil {
			err = errors.Join(err, removeErr)
		}
	}()

	file, err := newArchiveFile(dir.root, f.archiveName())
	if err != nil {
		return err
	}

	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close the archive: %w", closeErr))
		}
	}()

	sum, err := f.download(ctx, conn, file, host)
	if err != nil {
		return err
	}

	err = writeLine(out.stderr, pluginInstallName, "downloaded %s, sha256 %s\n", f.label(), sum)
	if err != nil {
		return err
	}

	child.file = file

	child.archive, err = dir.archiveArgument(file, f.archiveName(), host.goos)
	if err != nil {
		return err
	}

	// The quoted form shows a hidden character of the path.
	err = writeLine(out.stderr, pluginInstallName, "running %q\n", child.program)
	if err != nil {
		return err
	}

	return f.install(ctx, child, out.stdout, out.stderr)
}

// pulumiPath returns the full path of the Pulumi CLI that name selects.
//
// A name with a path separator is the choice of the person: a relative one
// starts at the current directory. A name without one comes from PATH, and
// PATH must not select a program of the current directory: a project that the
// person downloaded could hold one.
func pulumiPath(name string) (string, error) {
	if strings.ContainsRune(name, filepath.Separator) {
		full, err := filepath.Abs(name)
		if err != nil {
			return "", fmt.Errorf("%q: %w", name, err)
		}

		found, err := exec.LookPath(full)
		if err != nil {
			return "", fmt.Errorf("look up the program: %w", err)
		}

		return found, nil
	}

	found, err := exec.LookPath(name)
	if errors.Is(err, exec.ErrDot) {
		return "", fmt.Errorf("%q: %w", name, errPulumiPath)
	}

	if err != nil {
		return "", fmt.Errorf("look up the program: %w", err)
	}

	// Defense in depth: LookPath reports a relative result with ErrDot. This
	// check stays because the GODEBUG variable can turn that report off.
	if !filepath.IsAbs(found) {
		return "", fmt.Errorf("%q: %w", name, errPulumiPath)
	}

	// LookPath accepts a PATH entry that is the full path of the current
	// directory. The comparison of the files sees through a symbolic link.
	dir, err := os.Stat(filepath.Dir(found))
	if err != nil {
		return "", fmt.Errorf("read the directory of the program: %w", err)
	}

	current, err := os.Stat(".")
	if err != nil {
		return "", fmt.Errorf("read the current directory: %w", err)
	}

	if os.SameFile(dir, current) {
		return "", fmt.Errorf("%q: %w", name, errPulumiPath)
	}

	return found, nil
}

// archiveDir is the directory of one run. root stays open for the whole run, so
// that another directory at path changes nothing.
type archiveDir struct {
	path string
	root *os.Root
}

// newArchiveDir makes a directory that only this user can open.
func newArchiveDir() (*archiveDir, error) {
	// MkdirTemp makes a new directory with mode 0700.
	path, err := os.MkdirTemp("", "opendustpan-plugin-")
	if err != nil {
		return nil, fmt.Errorf("make a directory for the archive: %w", err)
	}

	return openArchiveDir(path, os.Geteuid())
}

// openArchiveDir opens the directory at path for the user uid.
//
// Defense in depth: MkdirTemp makes the directory with this mode and owner.
// The check stays because another user can replace it before the open when the
// temporary directory of the system has no sticky bit.
func openArchiveDir(path string, uid int) (*archiveDir, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, fmt.Errorf("open the archive directory: %w", err)
	}

	info, err := root.Stat(".")
	if err == nil {
		const ownerOnly = 0o700

		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int64(owner.Uid) != int64(uid) || info.Mode().Perm() != ownerOnly {
			err = errArchiveDir
		}
	}

	if err != nil {
		return nil, errors.Join(fmt.Errorf("check the archive directory: %w", err), root.Close())
	}

	return &archiveDir{path: path, root: root}, nil
}

// remove deletes the archive name, if it still has a name, and the directory.
// The archive goes through root.
func (d *archiveDir) remove(name string) error {
	err := d.root.Remove(name)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}

	err = errors.Join(err, d.root.Close())

	// Rmdir deletes an empty directory only, not a file or a link that replaced
	// it.
	if rmErr := syscall.Rmdir(d.path); rmErr != nil {
		err = errors.Join(err, &fs.PathError{Op: "rmdir", Path: d.path, Err: rmErr})
	}

	if err != nil {
		return fmt.Errorf("delete the downloaded archive: %w", err)
	}

	return nil
}

// archiveArgument returns the value of --file for the checked archive file
// name of the directory.
//
// On Linux it deletes the name and gives the open file to the Pulumi CLI as a
// descriptor, so no path leads to the archive after the check. On macOS the
// Pulumi CLI opens the path again. On both systems another process of the same
// user can still change the archive: on Linux through the descriptors in
// /proc, on macOS through the path.
func (d *archiveDir) archiveArgument(file *os.File, name, goos string) (string, error) {
	// A descriptor can share its offset with file.
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("read the archive again: %w", err)
	}

	if goos != linuxOS {
		return filepath.Join(d.path, name), nil
	}

	if err := d.root.Remove(name); err != nil {
		return "", fmt.Errorf("delete the name of the archive: %w", err)
	}

	return pulumiArchiveFD, nil
}

// archiveName is the file name of the archive.
func (f *pluginInstallFlags) archiveName() string {
	return registry.PluginArchiveName(f.plugin.Name, f.version, f.goos+"_"+f.arch)
}

// download saves the archive in file and returns its SHA-256. It
// returns an error for an archive that does not have the SHA-256 that the
// server checked.
func (f *pluginInstallFlags) download(
	ctx context.Context, conn inventoryConn, file io.Writer, host pluginInstallHost,
) (string, error) {
	client, err := inventoryHTTPClient(conn.caFile, f.again(), conn.allowTLS12)
	if err != nil {
		return "", err
	}

	client.Timeout = host.timeout
	// Defense in depth: do not send the token to another route or host through
	// a redirect.
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }

	route := inventoryPath("namespaces", f.plugin.Namespace.String(), "registry", "plugins", f.archiveName())

	// The archive goes to a file and is never printed. save limits its size.
	ctx = servertext.KeepFileBody(ctx)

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

	sum, err := f.save(resp, file, host.maxBytes)

	if closeErr := resp.Body.Close(); err == nil && closeErr != nil {
		err = f.requestError(closeErr)
	}

	return sum, err
}

func (f *pluginInstallFlags) requestError(err error) error {
	return fmt.Errorf("%w: download %s: %w: check --server and %s", ErrInventoryRequest, f.label(), err, f.again())
}

// save writes the body of resp to file, at most maxBytes, and compares its
// SHA-256 with the header. It hashes the same bytes that it writes.
func (f *pluginInstallFlags) save(resp *http.Response, file io.Writer, maxBytes int64) (string, error) {
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: download %s: %s", ErrInventoryRequest, f.label(),
			inventoryAnswerText(resp.StatusCode, decodeInventoryError(resp).text, pluginInstallName))
	}

	// Defense in depth: the comparison below refuses a wrong checksum too. This
	// check stays so that an answer with no usable checksum writes no byte.
	want := resp.Header.Get(pluginChecksumHeader)
	if !pluginChecksumRE.MatchString(want) {
		return "", f.checksumError()
	}

	hash := sha256.New()
	// One byte more than the bound tells an archive that is too large.
	n, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(resp.Body, maxBytes+1))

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

// newArchiveFile makes the file name in root, which only this user can read.
// Defense in depth: the allowlists of the arguments refuse a path in name, and
// the directory is new. The root stays so that no name can make a file outside
// it, and O_EXCL stays so that the command never writes to a file or a link
// that is there already.
func newArchiveFile(root *os.Root, name string) (*os.File, error) {
	const ownerOnly = 0o600

	file, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, ownerOnly)
	if err != nil {
		return nil, fmt.Errorf("make the archive file: %w", err)
	}

	return file, nil
}

func (f *pluginInstallFlags) checksumError() error {
	return fmt.Errorf("the archive of %s %w: %s", f.label(), errPluginChecksum, f.again())
}

// pulumiRun is one run of the Pulumi CLI. archive is the value of --file, and
// file is the open archive.
type pulumiRun struct {
	program, archive string
	file             *os.File
	env              []string
	// stop is the time between the interrupt and the kill.
	stop time.Duration
}

// install runs the Pulumi CLI with an argument list, never a shell.
func (f *pluginInstallFlags) install(ctx context.Context, run pulumiRun, stdout, stderr io.Writer) error {
	args := []string{"plugin", "install", "resource", f.plugin.Name, f.version, "--file", run.archive}
	// #nosec G204 -- pulumiPath resolves the local user’s choice of executable. The plugin
	// name and version have passed their allowlists. Pass each argument directly.
	cmd := exec.CommandContext(ctx, run.program, args...)
	cmd.Env = run.env
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.ExtraFiles = []*os.File{run.file}
	// The Pulumi CLI ends at once on an interrupt and can leave a part of the
	// plugin, which the next install repairs. The kill is for a program that
	// ignores the interrupt. It does not reach the children of the program.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = run.stop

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

// pulumiEnv returns the environment of the Pulumi CLI: only the variables of
// this list that have a value. It holds no variable of the opendustpan command
// and not PULUMI_ACCESS_TOKEN, because the install of a local file needs no
// token. It holds no proxy variable either: the install sends no request, and
// the address of a proxy can hold a password.
//
// It returns an error for a variable that holds a token. It does not leave the
// variable out: with no PULUMI_HOME, the Pulumi CLI installs the plugin in
// another directory and reports success.
func pulumiEnv(requestToken string) ([]string, error) {
	// The file may have rotated since the command selected its credential.
	tokens := append([]string{requestToken}, strings.Split(os.Getenv("DUSTPAN_ADMIN_TOKEN"), ",")...)
	tokens = append(tokens, strings.Split(os.Getenv("DUSTPAN_DEV_ADMIN_TOKEN"), ",")...)

	if path := strings.TrimSpace(os.Getenv("DUSTPAN_ADMIN_TOKEN_FILE")); path != "" {
		more, err := readAdminTokenFile(path)
		if err != nil {
			return nil, err
		}

		tokens = append(tokens, more...)
	}

	var vars []string

	for _, v := range []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"TMPDIR=" + os.Getenv("TMPDIR"),
		"PULUMI_HOME=" + os.Getenv("PULUMI_HOME"),
		"PULUMI_SKIP_UPDATE_CHECK=true",
	} {
		if !strings.HasSuffix(v, "=") {
			vars = append(vars, v)
		}
	}

	if err := checkNoToken(vars, tokens); err != nil {
		return nil, err
	}

	return vars, nil
}

// checkNoToken returns an error that names the first variable of vars whose
// value holds one of tokens. The error never holds the value.
//
// Defense in depth: the list of pulumiEnv names no variable for a token. This
// check stays because a person can put a token in any of them. It finds the
// token as it is, not an encoded form.
func checkNoToken(vars, tokens []string) error {
	for _, v := range vars {
		name, value, _ := strings.Cut(v, "=")

		for _, token := range tokens {
			token = strings.TrimSpace(token)
			if token != "" && strings.Contains(value, token) {
				return fmt.Errorf("%s %w", name, errEnvToken)
			}
		}
	}

	return nil
}
