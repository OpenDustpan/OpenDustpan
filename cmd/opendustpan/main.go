// Command opendustpan runs the OpenDustpan server with the built-in adapters.
//
//	opendustpan --version
//	opendustpan serve [flags]
//	opendustpan dev [flags]
//	opendustpan dev reset [--data-dir <dir>]
//	opendustpan key generate --out <path>
//	opendustpan doctor [flags]
//	opendustpan health [flags]
//	opendustpan namespace create [flags] <name>
//	opendustpan upgrade check [flags]
//	opendustpan backup check [flags]
//	opendustpan backup [flags]
//	opendustpan restore [flags]
//	opendustpan store check [flags]
//	opendustpan job steps validate <file>
//	opendustpan audit-chain status [flags]
//	opendustpan audit-chain approve [flags]
//
// Every flag can also be set through the environment variable shown in its
// help text. The bootstrap admin token is read from DUSTPAN_ADMIN_TOKEN or
// from the file in DUSTPAN_ADMIN_TOKEN_FILE only, never from a flag, so it does
// not appear in process listings; serve clears DUSTPAN_ADMIN_TOKEN from its
// environment after the read. The
// key-encryption key comes from DUSTPAN_KEY_ENCRYPTION_KEY or from the file in
// DUSTPAN_KEY_ENCRYPTION_KEY_FILE only, never from a flag. Serve needs a key
// and a database that the operator sets: it has no default for either, it
// makes no key, and it stops before it opens the database when one is
// missing.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/internal/defaultlog"
	"opendustpan.org/opendustpan/internal/egress/providernet"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/instance"
	"opendustpan.org/opendustpan/internal/logguard"
	"opendustpan.org/opendustpan/internal/servertext"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	blobs3 "opendustpan.org/opendustpan/pkg/blob/s3"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

var (
	errKeyFilePermissions = errors.New("key file allows group or other access")
	// errServeArgument reports an argument of serve that is not a flag.
	errServeArgument = errors.New("serve takes flags only: remove the argument")
	// errSQLitePathEmpty reports a --database value of sqlite: with no file path.
	errSQLitePathEmpty = errors.New(
		"the file path in --database (DUSTPAN_DATABASE) is empty: write the path after sqlite:, " +
			"for example sqlite:/var/lib/opendustpan/dustpan.db",
	)
	// errTLSCertMissing reports --tls-key without --tls-cert.
	errTLSCertMissing = errors.New(
		"TLS certificate is missing: set --tls-cert (DUSTPAN_TLS_CERT) or clear --tls-key",
	)
	// errTLSKeyMissing reports --tls-cert without --tls-key.
	errTLSKeyMissing = errors.New(
		"TLS key is missing: set --tls-key (DUSTPAN_TLS_KEY) or clear --tls-cert",
	)
	// errSizeLimit reports a negative size limit.
	errSizeLimit = errors.New(
		"size limits must not be negative: set --max-checkpoint-bytes, --max-secret-batch-bytes, --max-state-bytes, --max-body-bytes-in-flight or --blob-cache-bytes to 0 or more",
	)
	// errPluginSpools reports a negative bound of the plugin download spools.
	errPluginSpools = errors.New(
		"the plugin spool bound must not be negative: set --max-plugin-spools (DUSTPAN_MAX_PLUGIN_SPOOLS) and --max-plugin-spools-per-principal (DUSTPAN_MAX_PLUGIN_SPOOLS_PER_PRINCIPAL) to 0 or more",
	)
	// errDeltaCutoff reports a negative checkpoint delta cutoff. Zero turns
	// the delta capability off, so only negative values fail.
	errDeltaCutoff = errors.New(
		"checkpoint delta cutoff must not be negative: set --checkpoint-delta-cutoff (DUSTPAN_CHECKPOINT_DELTA_CUTOFF) to 0 or more",
	)
	// errNoKey reports serve with no key-encryption key. Serve returns it
	// before it opens the database.
	errNoKey = errors.New(
		"no key-encryption key is set: set --key-encryption-key-file (DUSTPAN_KEY_ENCRYPTION_KEY_FILE) " +
			"or DUSTPAN_KEY_ENCRYPTION_KEY. To make a key file, run: opendustpan key generate --out <path>",
	)
	// errNoKeyTrial is errNoKey for a person who most likely wants a trial.
	errNoKeyTrial = errors.New("no key-encryption key is set. For a trial, run: opendustpan dev")
	// errNoDatabase reports serve with no database.
	errNoDatabase = errors.New(
		"no database is set: set --database (DUSTPAN_DATABASE), for example sqlite:/var/lib/opendustpan/dustpan.db",
	)
	// errDevEnvironment reports serve in a shell that holds DUSTPAN_DEV.
	errDevEnvironment error = &refusalError{
		text:  "DUSTPAN_DEV is set. The dev.env file of opendustpan dev sets it. Start serve in a new shell.",
		cause: nil,
	}
	// errDevKeyRefused reports a key file that opendustpan dev made.
	errDevKeyRefused = errors.New(
		"the key file was made by opendustpan dev: serve refuses it. Set --key-encryption-key-file to a key " +
			"from: opendustpan key generate --out <path>",
	)
)

// version is the server version. The build stamps it with
// -ldflags "-X main.version=...". A build with no stamp prints dev.
var version = "dev"

const (
	// keyEnvVar holds the base64 key-encryption key. It wins when both key
	// settings are present.
	keyEnvVar = "DUSTPAN_KEY_ENCRYPTION_KEY"
	// devEnvVar is set by the dev.env file of opendustpan dev. Serve refuses a
	// shell that holds it.
	devEnvVar = "DUSTPAN_DEV"
	// keyFileEnvVar names a file holding the base64 key-encryption key.
	keyFileEnvVar = "DUSTPAN_KEY_ENCRYPTION_KEY_FILE"
	// keyFileMode is the mode of a key file: owner only.
	keyFileMode = cli.KeyFileMode
	// keyFilePrivateBits are the permission bits the key file must not set:
	// group or other access of any kind.
	keyFilePrivateBits = 0o077
	// blobDirPerm is the mode the server creates the blob directory with:
	// owner only, so state content does not leak through shared directories.
	blobDirPerm = 0o700
	// defaultS3Region signs S3 requests when --s3-region is empty. Both S3
	// settings stay optional for AWS (ADR 31 decision 6).
	defaultS3Region = "us-east-1"
	// schemeHTTP and schemeHTTPS name the URL schemes of S3 endpoints and
	// of the health probe.
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// exitCoder is an error with its own exit code.
type exitCoder interface {
	ExitCode() int
}

func main() {
	redirectDefaultLog()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	code := execute(ctx, os.Args[1:], os.Stdout, os.Stderr, run)

	stop()

	if code != 0 {
		os.Exit(code)
	}
}

// execute runs the command of args with command, prints its error and returns the
// exit code. It removes the admin tokens from what a client command prints, and
// from each error. It knows the tokens of the variable from the start. The
// function that loads the tokens for a command adds those of the token file: the
// file can be a pipe that gives its text one time, so execute does not read it.
//
// Defense in depth: the transport of the client commands removes the
// credentials of a request from its answer. This layer does not rely on it.
//
// The commands serve, dev and host get the writers as they are: they print no
// text of a server that got an admin token, dev and host print a new token for
// the person who starts them, and all three check for a terminal.
func execute(
	ctx context.Context, args []string, stdout, stderr io.Writer,
	command func(ctx context.Context, args []string, stdout, stderr io.Writer) error,
) int {
	tokens := strings.Split(os.Getenv(adminTokenEnvVar), ",")
	out := servertext.NewWriter(stdout, servertext.New(tokens...))
	errOut := servertext.NewWriter(stderr, servertext.New(tokens...))

	var err error

	if len(args) > 0 && slices.Contains([]string{"serve", "dev", "host"}, args[0]) {
		err = command(ctx, args, stdout, stderr)
	} else {
		err = command(servertext.WithWriters(ctx, out, errOut), args, out, errOut)
	}

	if flushErr := errors.Join(out.Flush(), errOut.Flush()); err == nil {
		err = flushErr
	}

	if err != nil {
		writeErrorLine(errOut, "opendustpan", err)
	}

	return exitCodeOf(err)
}

// exitCodeOf returns the exit code of an error: the code of an error that
// carries one, or 1 for any other error.
func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}

	var coder exitCoder
	if errors.As(err, &coder) {
		return coder.ExitCode()
	}

	return 1
}

// common holds the flags shared by every subcommand.
type common struct {
	database     string
	installation string
}

func (c *common) register(fs *flag.FlagSet) {
	cli.ByFlag("database").String(fs, &c.database)
	cli.ByFlag("installation").String(fs, &c.installation)
}

// redirectDefaultLog sends the default logger of the standard library to standard
// error, with no text of a line. net/http writes the bytes of an answer that it
// did not expect to that logger, and they can hold a token or a password.
func redirectDefaultLog() {
	defaultlog.Redirect(slog.New(logguard.New(slog.NewTextHandler(os.Stderr, nil))))
}

// serveCommand runs the serve subcommand of the binary, with the fixed drain
// period of production.
func serveCommand(ctx context.Context, args []string, stderr io.Writer) error {
	return serveWith(ctx, args, stderr, isTerminalWriter(stderr), dustpan.DefaultDrainPeriod)
}

// serveWith runs serve with an explicit terminal flag for stderr and the drain
// period between the stop and the shutdown. The binary passes
// dustpan.DefaultDrainPeriod. The tests drive the trial hint of the refusals
// with a fake terminal, and pass no drain, so that a test does not wait 10
// seconds at each stop of the server.
func serveWith(ctx context.Context, args []string, stderr io.Writer, terminal bool, drain time.Duration) error {
	var f serveFlags

	f.drainPeriod = drain

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)

	fs.SetOutput(stderr)
	setServeUsage(fs, stderr)

	if err := f.register(fs); err != nil {
		return fmt.Errorf("read settings: %w", err)
	}

	if err := cli.Parse(fs, args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	if fs.NArg() > 0 {
		// The argument can be a database URL after "--database=" and a space, so
		// the error does not show it.
		return errServeArgument
	}

	if err := refuseDevEnvironment(os.LookupEnv); err != nil {
		return err
	}

	stopHangup := f.catchHangup()
	defer stopHangup()

	// The start resolves against the real variables. A variable changes
	// only at a restart, and the server clears the secret variables after
	// it reads them: each reload resolves against a snapshot that keeps no
	// sensitive value, only its fingerprint (ADR 63 decision 5).
	f.args = args
	f.lookup = cli.SnapshotEnv(os.LookupEnv, cli.DeclaredEnvs())

	if err := f.resolveLayers(fs, os.LookupEnv); err != nil {
		return err
	}

	if err := f.check(); err != nil {
		return f.nameSource(err)
	}

	if err := f.checkTLSFiles(); err != nil {
		return f.nameSource(err)
	}

	if err := f.requireDecisions(terminal, os.LookupEnv); err != nil {
		return err
	}

	// The key and the database come first: with neither, the person most
	// likely wants a trial, and that error names dev.
	if err := f.checkPlainHTTP(); err != nil {
		return f.nameSource(err)
	}

	if err := checkDatabaseFlag(f.database, f.allowInsecureDatabase); err != nil {
		return f.nameSource(err)
	}

	// The log of the settings shows each path, so a path that names no file is
	// refused before it: it can be a secret that was put in the wrong setting.
	if err := f.checkPaths(); err != nil {
		return f.nameSource(err)
	}

	return schemaRefusal(kindRefusal(f.nameSource(f.run(ctx, stderr)), commandServe), commandServe, "")
}

// serveFlags holds the settings of the serve subcommand.
type serveFlags struct {
	common

	// file holds the decoded configuration file, nil without --config.
	// resolved holds the effective value and the source of each setting
	// for the start log (ADR 63 decision 7).
	file     cli.ConfigFile
	resolved []cli.Resolved
	// selected are the components of this process, set by check. passed reads
	// them.
	selected []string

	// args and lookup are the command line and the environment snapshot
	// of the start. A reload of the configuration file resolves against
	// them again. fileSum is the SHA-256 of the file at start.
	args    []string
	lookup  cli.LookupFunc
	fileSum [sha256.Size]byte

	// installationKind is the kind of the command: empty means production.
	// Only the dev command sets it.
	installationKind installation.Kind

	// hup receives SIGHUP from the parse of the flags on, when --config
	// names a file. The reloader reads it.
	hup chan os.Signal

	// instanceID names this process in the audit entries that it writes
	// on its own (ADR 63 decision 10).
	instanceID string

	// instanceName is the stable name of the version row of this process
	// (--instance-name). Empty means the instance ID.
	instanceName string

	// drainPeriod is the time between the stop and the shutdown, in which
	// GET /health/ready answers 503. serveCommand sets
	// dustpan.DefaultDrainPeriod; no flag sets it.
	drainPeriod time.Duration

	config                    string
	listen                    string
	consoleDir                string
	origins                   string
	consoleContentTypeOptions string
	consoleFrameOptions       string
	consoleCSP                string
	consoleHSTS               string
	tlsCert                   string
	tlsKey                    string
	publicURL                 string
	allowPlainHTTP            bool
	allowTLS12                bool
	tls12Destinations         string
	issuerBaseURL             string
	oidcIssuer                string
	oidcProvider              string
	oidcDisplayName           string
	oidcClientID              string
	oidcScopes                string
	oidcNoAutoCreate          bool
	ldap                      ldapFlags
	trustedProxies            string
	trustedProxyHeader        string
	ipAllowlists              bool
	freshAuthEnabled          bool
	gitHostAllowedRanges      string
	casAllowedRanges          string
	headerAllowedRanges       string
	allowPlainConnections     bool
	egressPublicOnly          bool
	profileProviderNetworks   string
	profileCACertificates     string
	blobDir                   string
	blobStore                 string
	s3Endpoint                string
	s3Region                  string
	backupTarget              string
	allowDevBackups           bool
	logLevel                  string
	logFormat                 string
	brandingPreset            string
	// layer is the static layer of the settings resource. settingsSync records
	// it in the store.
	layer               *cli.StaticLayer
	settingsSync        func(ctx context.Context) error
	components          string
	keyFile             string
	maxCheckpointBytes  int64
	maxSecretBatchBytes int64
	maxStateBytes       int64
	blobCacheBytes      int64
	// passwordHashBudgetKiB is the memory that the password hashes of the
	// instance share, in KiB.
	passwordHashBudgetKiB int64
	// passwordHashBudget is passwordHashBudgetKiB after checkFlags checked it.
	passwordHashBudget          uint32
	maxBodyBytesInFlight        int64
	maxPluginSpools             int64
	maxPluginSpoolsPerPrincipal int64
	checkpointDeltaCutoff       int64
	disablePulumiJournaling     bool

	// databaseAllowWideFileMode lets serve start on a SQLite database file
	// that group or other users can access. The default is off.
	databaseAllowWideFileMode bool
	// allowInsecureDatabase lets serve open a PostgreSQL store with a
	// transport below verify-full. The default is off.
	allowInsecureDatabase bool
	auditChain            string
	softDeleteRetention   string
	// retention is softDeleteRetention after the check.
	retention time.Duration
	// planRetention and jobLogRetention are the retention flags. jobRetention is
	// their value after the check.
	planRetention, jobLogRetention string
	jobRetention                   history.RetentionSettings
	auditSinks                     []string
	auditSinkAllowedRanges         string
	auditSinkRanges                []netip.Prefix
	// destinationPorts holds the ports, besides 443, that a notification
	// destination may use.
	destinationPorts string
	logSinks         []string
	// app is the application logger and its sinks, set by run.
	app                 appLog
	auditSigningKeyFile string
	auditVerifyKeysFile string
	auditCheckpoints    bool
}

// kind answers the installation kind of the command: production for serve,
// and the kind that dev sets for the server code that dev shares with serve.
func (f *serveFlags) kind() installation.Kind {
	if f.installationKind == "" {
		return installation.KindProduction
	}

	return f.installationKind
}

// check refuses settings that are wrong together or out of range: the TLS
// pair, the log level and format, the size limits, the delta cutoff, the
// soft-delete retention, the trusted proxies and the password hash budget. It
// keeps the parsed retention in f.retention and the checked hash budget in
// f.passwordHashBudget.
// Serve runs it at start and on each reload of the configuration file.
//
// Each check marks the settings that it read with passed, after they passed. The
// log, the audit entry and the settings API show only a marked value.
func (f *serveFlags) check() error {
	set, setErr := dustpan.ParseComponents(f.components)
	if setErr != nil {
		return refuse("components", errComponents, setErr)
	}

	f.selected = set.Strings()
	cli.MarkDeclared(f.resolved, f.selected)
	f.passed("components")

	if err := f.checkNames(); err != nil {
		return err
	}

	if err := checkLogFlags(f.logLevel, f.logFormat); err != nil {
		return err
	}

	f.passed("log-level", "log-format")

	if err := f.checkLimits(); err != nil {
		return err
	}

	if _, err := audit.ParseChainSetting(f.auditChain); err != nil {
		return refuse("audit-chain", errAuditChain, err)
	}

	f.passed("audit-chain")

	retention, err := parseRetention(f.softDeleteRetention)
	if err != nil {
		return err
	}

	f.retention = retention
	f.passed("soft-delete-retention")

	if err := f.checkJobRetention(); err != nil {
		return err
	}

	if err := f.checkCheckpointFlags(); err != nil {
		return err
	}

	if err := f.checkEgressFlags(); err != nil {
		return err
	}

	ranges, parseErr := parseRanges("audit-sink-allowed-ranges", f.auditSinkAllowedRanges)
	if parseErr != nil {
		return parseErr
	}

	f.auditSinkRanges = ranges
	f.passed("audit-sink-allowed-ranges")

	if err := f.checkStorageFlags(); err != nil {
		return err
	}

	return f.checkFlagValues()
}

// passed marks the settings names as checked by this process.
func (f *serveFlags) passed(names ...string) { cli.MarkChecked(f.resolved, f.selected, names...) }

// checkCountFlags refuses a negative checkpoint delta cutoff and a negative
// bound of the plugin download spools.
func checkCountFlags(deltaCutoff, pluginSpools, pluginSpoolsPerPrincipal int64) error {
	if deltaCutoff < 0 {
		return errDeltaCutoff
	}

	if pluginSpools < 0 || pluginSpoolsPerPrincipal < 0 {
		return errPluginSpools
	}

	return nil
}

// checkNames refuses an incomplete TLS pair, a --listen value that is not host:port and an
// --installation value that is not a valid installation name. Each error
// names the flag, so the operator sees the error before the database opens.
func (f *serveFlags) checkNames() error {
	if err := checkTLSFlags(f.tlsCert, f.tlsKey); err != nil {
		return err
	}

	if err := cli.CheckListenForm(cli.SourceDefault, f.listen); err != nil {
		return err
	}

	// Defense in depth: the server parses the public URL again when it
	// starts; this check stays so that the error names the flag and comes
	// before the database opens. It rejects the value and never changes it.
	if _, err := baseurl.Parse(f.publicURL); err != nil {
		return refuse("public-url", errPublicURL, nil)
	}

	// Defense in depth: the server checks the issuer base URL and reads the
	// name of the preset again. These checks stay so that the start stops
	// before the log of the settings shows a value of another form.
	if err := profile.CheckIssuerBaseURL(f.issuerBaseURL); err != nil {
		return refuse("issuer-base-url", errIssuerBaseURL, nil)
	}

	if !cli.ValidBrandingPreset(f.brandingPreset) {
		return refuse("branding-preset", errBrandingPreset, nil)
	}

	if _, err := namespace.ParseInstallationName(f.installation); err != nil {
		return refuse("installation", errInstallationName, err)
	}

	// Defense in depth: the server and the store check the name too; this
	// check stays so that the error names the flag and comes before the
	// database opens. It rejects the value and never changes it. The error
	// does not quote the value, so a control character never reaches the
	// output.
	if f.instanceName != "" {
		if err := instance.CheckName(f.instanceName); err != nil {
			return refuse("instance-name", errInstanceName, err)
		}
	}

	f.passed("listen", "public-url", "issuer-base-url", "branding-preset", "installation", "instance-name")

	return nil
}

// checkProxyFlags refuses a trusted proxy list or header that the server
// refuses, with the rules of internal/clientip, so a reload of the
// configuration file refuses the same values as the start.
func checkProxyFlags(list, header string) error {
	prefixes, err := clientip.ParseList(list)
	if err != nil {
		return refuseItem("trusted-proxies", errProxies, err, splitList(list), func(item string) bool {
			_, itemErr := clientip.ParseList(item)

			return itemErr == nil
		})
	}

	parsed, err := clientip.ParseHeader(header)
	if err != nil {
		return refuse("trusted-proxy-header", errProxyHeader, err)
	}

	if _, err := clientip.NewResolver(prefixes, parsed); err != nil {
		return refuse("trusted-proxies", errProxies, err)
	}

	return nil
}

// register registers the serve flags. It returns the error of each bool
// variable that holds a value that is not a bool, so the start stops before
// it reads the flags.
func (f *serveFlags) register(fs *flag.FlagSet) error {
	cli.ByFlag("config").String(fs, &f.config)
	f.common.register(fs)
	wideErr := cli.ByFlag("database-allow-wide-file-mode").Bool(fs, &f.databaseAllowWideFileMode)
	insecureErr := cli.ByFlag(cli.AllowInsecureDatabaseFlag).Bool(fs, &f.allowInsecureDatabase)
	netErr := f.registerNet(fs)
	limitsErr := f.registerLimits(fs)
	storageErr := f.registerStorage(fs)
	f.registerKey(fs)

	return errors.Join(wideErr, insecureErr, netErr, limitsErr, storageErr)
}

// resolveLayers reads the configuration file that --config names and
// applies the precedence flag > env > file > default to each serve setting
// (ADR 63 decision 1). A refused file stops the start.
func (f *serveFlags) resolveLayers(fs *flag.FlagSet, lookup cli.LookupFunc) error {
	if strings.TrimSpace(f.config) != "" {
		data, err := cli.ReadConfigBytes(strings.TrimSpace(f.config))
		if err != nil {
			return cli.NameSource(err, func(s *cli.Setting) cli.Source { return s.SourceIn(fs) })
		}

		file, err := cli.ParseConfig(data)
		if err != nil {
			return err
		}

		f.file = file
		f.fileSum = sha256.Sum256(data)
	}

	resolved, err := cli.Resolve(fs, cli.ServeSettings(), lookup, f.file)
	if err != nil {
		return fmt.Errorf("resolve settings: %w", err)
	}

	f.resolved = resolved

	// The file above opened, or there is no file. Every component reads it.
	f.passed("config")

	return cli.RefuseFlagPassword(fs, resolved)
}

// registerKey registers the key-encryption key file flags. The key itself
// never appears here: it comes from DUSTPAN_KEY_ENCRYPTION_KEY or from the
// file, so it does not show in process listings.
func (f *serveFlags) registerKey(fs *flag.FlagSet) {
	cli.ByFlag("key-encryption-key-file").String(fs, &f.keyFile)
}

// registerStorage registers the blob store, S3 and backup target flags.
// Credentials never appear here: they come from AWS_ACCESS_KEY_ID,
// AWS_SECRET_ACCESS_KEY and AWS_SESSION_TOKEN only.
func (f *serveFlags) registerStorage(fs *flag.FlagSet) error {
	cli.ByFlag("blob-store").String(fs, &f.blobStore)
	cli.ByFlag("blob-cache-bytes").Int64(fs, &f.blobCacheBytes)
	cli.ByFlag("password-hash-memory-budget-kib").Int64(fs, &f.passwordHashBudgetKiB)
	cli.ByFlag("s3-endpoint").String(fs, &f.s3Endpoint)
	cli.ByFlag("s3-region").String(fs, &f.s3Region)
	cli.ByFlag("backup-target").String(fs, &f.backupTarget)
	devBackupsErr := cli.ByFlag(cli.UnsafeAllowDevBackupsFlag).Bool(fs, &f.allowDevBackups)
	cli.ByFlag("audit-chain").String(fs, &f.auditChain)
	cli.ByFlag("audit-sink").List(fs, &f.auditSinks)
	cli.ByFlag("audit-sink-allowed-ranges").String(fs, &f.auditSinkAllowedRanges)
	cli.ByFlag("destination-ports").String(fs, &f.destinationPorts)
	checkpointsErr := cli.ByFlag("audit-checkpoints").Bool(fs, &f.auditCheckpoints)
	cli.ByFlag("audit-signing-key-file").String(fs, &f.auditSigningKeyFile)
	cli.ByFlag("audit-verify-keys-file").String(fs, &f.auditVerifyKeysFile)

	return errors.Join(devBackupsErr, checkpointsErr)
}

// consoleHeaders answers the console header settings of the flags.
func (f *serveFlags) consoleHeaders() dustpan.ConsoleHeaders {
	return dustpan.ConsoleHeaders{
		ContentTypeOptions:      f.consoleContentTypeOptions,
		FrameOptions:            f.consoleFrameOptions,
		ContentSecurityPolicy:   f.consoleCSP,
		StrictTransportSecurity: f.consoleHSTS,
	}
}

// registerNet registers the network and console flags. It returns the error of
// each bool variable that holds a value that is not a bool.
func (f *serveFlags) registerNet(fs *flag.FlagSet) error {
	cli.ByFlag("components").String(fs, &f.components)
	cli.ByFlag("instance-name").String(fs, &f.instanceName)
	cli.ByFlag("listen").String(fs, &f.listen)
	cli.ByFlag("console-dir").String(fs, &f.consoleDir)
	cli.ByFlag("allowed-origins").String(fs, &f.origins)
	cli.ByFlag("console-content-type-options").String(fs, &f.consoleContentTypeOptions)
	cli.ByFlag("console-frame-options").String(fs, &f.consoleFrameOptions)
	cli.ByFlag("console-csp").String(fs, &f.consoleCSP)
	cli.ByFlag("console-hsts").String(fs, &f.consoleHSTS)
	cli.ByFlag("tls-cert").String(fs, &f.tlsCert)
	cli.ByFlag("tls-key").String(fs, &f.tlsKey)
	cli.ByFlag("public-url").String(fs, &f.publicURL)
	plainHTTPErr := cli.ByFlag(cli.AllowPlainHTTPFlag).Bool(fs, &f.allowPlainHTTP)
	tls12Err := cli.ByFlag("allow-tls12").Bool(fs, &f.allowTLS12)
	cli.ByFlag("tls12-destinations").String(fs, &f.tls12Destinations)
	cli.ByFlag("issuer-base-url").String(fs, &f.issuerBaseURL)
	cli.ByFlag("trusted-proxies").String(fs, &f.trustedProxies)
	cli.ByFlag("trusted-proxy-header").String(fs, &f.trustedProxyHeader)
	allowlistsErr := cli.ByFlag("ip-allowlists").Bool(fs, &f.ipAllowlists)
	freshAuthErr := cli.ByFlag("fresh-auth-enabled").Bool(fs, &f.freshAuthEnabled)
	cli.ByFlag("git-host-allowed-ranges").String(fs, &f.gitHostAllowedRanges)
	cli.ByFlag("cas-allowed-ranges").String(fs, &f.casAllowedRanges)
	cli.ByFlag("header-allowed-ranges").String(fs, &f.headerAllowedRanges)
	plainConnErr := cli.ByFlag("allow-plain-connections").Bool(fs, &f.allowPlainConnections)
	egressErr := cli.ByFlag("egress-public-only").Bool(fs, &f.egressPublicOnly)
	cli.ByFlag("profile-provider-networks").String(fs, &f.profileProviderNetworks)
	cli.ByFlag("profile-ca-certificates").String(fs, &f.profileCACertificates)
	cli.ByFlag("oidc-issuer").String(fs, &f.oidcIssuer)
	cli.ByFlag("oidc-provider").String(fs, &f.oidcProvider)
	cli.ByFlag("oidc-display-name").String(fs, &f.oidcDisplayName)
	cli.ByFlag("oidc-client-id").String(fs, &f.oidcClientID)
	cli.ByFlag("oidc-scopes").String(fs, &f.oidcScopes)
	oidcErr := cli.ByFlag("oidc-no-auto-create").Bool(fs, &f.oidcNoAutoCreate)
	ldapErr := f.ldap.register(fs)
	cli.ByFlag("blob-dir").String(fs, &f.blobDir)
	cli.ByFlag("log-level").String(fs, &f.logLevel)
	cli.ByFlag("log-format").String(fs, &f.logFormat)
	cli.ByFlag("branding-preset").String(fs, &f.brandingPreset)
	cli.ByFlag("log-sink").List(fs, &f.logSinks)

	return errors.Join(plainHTTPErr, tls12Err, allowlistsErr, freshAuthErr, plainConnErr, egressErr, oidcErr, ldapErr)
}

// registerLimits registers the large-body size flags. It returns the error of
// the bool variable of the journal setting when it holds a value that is not
// a bool.
func (f *serveFlags) registerLimits(fs *flag.FlagSet) error {
	cli.ByFlag("max-checkpoint-bytes").Int64(fs, &f.maxCheckpointBytes)
	cli.ByFlag("max-secret-batch-bytes").Int64(fs, &f.maxSecretBatchBytes)
	cli.ByFlag("max-state-bytes").Int64(fs, &f.maxStateBytes)
	cli.ByFlag("max-body-bytes-in-flight").Int64(fs, &f.maxBodyBytesInFlight)
	cli.ByFlag("max-plugin-spools").Int64(fs, &f.maxPluginSpools)
	cli.ByFlag("max-plugin-spools-per-principal").Int64(fs, &f.maxPluginSpoolsPerPrincipal)
	cli.ByFlag("checkpoint-delta-cutoff").Int64(fs, &f.checkpointDeltaCutoff)
	journalErr := cli.ByFlag("disable-pulumi-journaling").Bool(fs, &f.disablePulumiJournaling)
	cli.ByFlag("soft-delete-retention").String(fs, &f.softDeleteRetention)
	f.registerJobRetention(fs)

	return journalErr
}

// run opens the store, runs the start-up checks and serves until ctx is done.
// It resolves the key-encryption key before it opens the database, so a
// missing key stops with the key error and never makes a key silently. Only
// when serve is about to make a key file does it open the store first: the
// store must hold no wrapped keys, because a new key cannot open them (issue
// 355). Serve then uses the same store.
func (f *serveFlags) run(ctx context.Context, stderr io.Writer) error {
	app, err := f.appLogFor(stderr) //nolint:contextcheck // The log writers outlive this call; close bounds them.
	if err != nil {
		return err
	}

	f.app = app
	logger := app.logger

	// The lines of the default logger go to the sinks of the server while it
	// runs. The defer comes back before the sinks close.
	defaultlog.Redirect(logger)

	defer closeAppLog(ctx, &app, stderr)
	defer redirectDefaultLog()

	cli.LogResolved(ctx, logger, f.resolved)

	f.instanceID = instance.NewID()
	if err := f.logComponents(ctx, logger); err != nil {
		return err
	}

	if dbErr := checkDatabaseFlag(f.database, f.allowInsecureDatabase); dbErr != nil {
		return dbErr
	}

	warnInsecureDatabase(ctx, logger, cli.DatabaseSettings{
		URL: f.database, AllowInsecure: f.allowInsecureDatabase,
	})

	authn, authErr := f.adminAuthenticator(ctx)
	if authErr != nil {
		return authErr
	}

	var st store

	defer func() {
		if st != nil {
			st.close()
		}
	}()

	wrapper, keyPresent, keyErr := directKeyWrapper()
	if keyErr != nil {
		return keyErr
	}

	if !keyPresent {
		path := strings.TrimSpace(f.keyFile)

		wrapper, keyErr = useKeyFile(path, logger)
		if keyErr != nil {
			return keyErr
		}

		f.warnKeyNextToData(logger, path)
	}

	storePolicy, policyErr := f.buildTLSPolicy()
	if policyErr != nil {
		return policyErr
	}
	opened, storeErr := openStore(
		ctx, f.database, logger, openMigrate, installation.KindProduction, f.databaseStoreOptions(storePolicy)...,
	)
	if storeErr != nil {
		return databaseOpenError(f.database, storeErr)
	}

	st = opened

	return f.serveWithStores(ctx, opened, authn, wrapper, logger)
}

// versionRowID answers the ID of the version row of this process: the
// instance name when --instance-name sets one, else the instance ID.
func (f *serveFlags) versionRowID() string {
	if f.instanceName != "" {
		return f.instanceName
	}

	return f.instanceID
}

// writeStartEntry writes the start entry of ADR 63 decision 10: one audit
// entry in the server scope with the channel startup, the instance ID as the
// subject and each setting with its layer and its effective value. The audit
// log is always on, so a failed write stops the start (decision 11).
func (f *serveFlags) writeStartEntry(ctx context.Context, entries audit.ServerStore) error {
	changes := append(cli.AuditSettings(f.resolved), kindChange(f.kind()))
	entry := cli.SettingsEntry(audit.ChannelStartup, f.instanceID, time.Now(), changes)

	if _, err := entries.AppendServer(ctx, entry); err != nil {
		return fmt.Errorf("write the start audit entry: %w", err)
	}

	return nil
}

// beforeServe returns the hook that runs after the start-up checks and before
// serving: it writes the start entry, records the static layer of the
// settings resource, and starts the reloader.
func (f *serveFlags) beforeServe(
	ctx context.Context, st store, logger *slog.Logger, reloads *reloadMetrics, started *startedReloader,
) func(context.Context) error {
	return func(hookCtx context.Context) error {
		// The clear leaves HTTP_PROXY, HTTPS_PROXY and ALL_PROXY set: they may
		// carry a password, but the Go HTTP client reads them once, at its first
		// outbound request. That request can come before this hook or after it,
		// by configuration: with an S3 blob store, the probe writes of
		// blobs3.Open come before it; without S3, the first request can come
		// after it. The clear would then make each later request skip the proxy.
		if clearErr := clearSensitiveEnv(hookCtx, logger, os.LookupEnv, os.Unsetenv); clearErr != nil {
			return clearErr
		}

		if startErr := f.writeStartEntry(hookCtx, st); startErr != nil {
			return startErr
		}

		f.syncSettings(hookCtx, logger)

		started.stop = f.startReloader(ctx, st, reloads.record, logger)

		return nil
	}
}

// databaseStoreOptions returns the options of the database open that the
// serve flags set.
func (f *serveFlags) databaseStoreOptions(p tlspolicy.Policy) []dustpan.StoreOption {
	opts := []dustpan.StoreOption{dustpan.WithStoreTLSPolicy(p)}
	if f.databaseAllowWideFileMode {
		opts = append(opts, dustpan.WithStoreAllowWideFileMode())
	}
	if f.allowInsecureDatabase {
		opts = append(opts, dustpan.WithStoreInsecureTransport())
	}
	return opts
}

// checkDatabaseFlag rejects a --database value with an unknown form before
// serve resolves the key file, so the backend error keeps its precedence.
func checkDatabaseFlag(database string, allowInsecure bool) error {
	switch {
	case strings.TrimSpace(database) == "":
		return errNoDatabase
	case strings.HasPrefix(database, "sqlite:"):
		// Defense in depth: the store checks the file path too; this check
		// stays so that an empty path gets its own error before the store
		// opens.
		if strings.TrimSpace(strings.TrimPrefix(database, "sqlite:")) == "" {
			return errSQLitePathEmpty
		}

		return checkSQLitePath(database)
	case strings.HasPrefix(database, "postgres://"), strings.HasPrefix(database, "postgresql://"):
		return checkDatabaseTransport(database, allowInsecure)
	default:
		return refuse("database", errUnknownBackend, nil)
	}
}

// checkSQLitePath refuses a URL in the place of the file path after sqlite:,
// before the store makes a file or a directory with a part of it in the name.
func checkSQLitePath(database string) error {
	if path, ok := strings.CutPrefix(database, "sqlite:"); ok && strings.Contains(path, "://") {
		return refuse("database", errSQLitePathURL, nil)
	}

	return nil
}

// databaseOpenError hides the path of the database file in an error of the open.
// The path is the value of --database, and it can be a secret in the wrong
// place, so the refusal shows the setting and a constant reason only. The cause
// stays for errors.Is. An error of a PostgreSQL store holds no part of the URL.
//
// An error about the content of the database holds no path, and names what to
// do, so it stays. Each other error is hidden: a new error of the store is then
// hidden too.
func databaseOpenError(database string, err error) error {
	if err == nil || !strings.HasPrefix(database, "sqlite:") {
		return err
	}

	// The error can be joined with an error of the close, which holds the path.
	if content := dustpan.StoreContentCause(err); content != nil {
		return content
	}

	switch {
	case errors.Is(err, dustpan.ErrStoreInUse):
		return refuse("database", errSQLiteInUse, err)
	case errors.Is(err, dustpan.ErrStoreFileMode):
		return refuse("database", errSQLiteFileMode, err)
	default:
		return refuse("database", errSQLiteOpen, err)
	}
}

// checkDatabaseTransport refuses a PostgreSQL URL whose transport the start
// does not accept, before the store opens: a host below sslmode verify-full
// without --allow-insecure-database, and a sslmode that can fall back to plain
// text with or without it. A value of another form passes: the form checks of
// the caller and of the store refuse it.
// Defense in depth: dustpan.OpenStore and the PostgreSQL store refuse such a
// URL too; this check stays so that serve and host create-temp-admin stop
// before they open the store, and do not rely on those checks.
func checkDatabaseTransport(database string, allowInsecure bool) error {
	if !cli.IsPostgresURL(database) {
		return nil
	}

	_, err := cli.DatabaseTransport(cli.DatabaseSettings{
		URL: database, AllowInsecure: allowInsecure,
	})

	return err
}

// warnInsecureDatabase logs one warning when --allow-insecure-database is set
// and the PostgreSQL URL has a host below sslmode verify-full. The line names
// the mode, the host and the setting, never another part of the URL.
func warnInsecureDatabase(ctx context.Context, logger *slog.Logger, s cli.DatabaseSettings) {
	if !s.AllowInsecure || !cli.IsPostgresURL(s.URL) {
		return
	}

	transport, err := cli.DatabaseTransport(s)
	if err != nil || transport.Verified() {
		return
	}

	// The text is the same as cli.DatabaseTransportWarning, which doctor
	// prints; a test checks that the two agree.
	logger.WarnContext(ctx, "the database connection has no verified TLS",
		slog.String("mode", string(transport.Mode)),
		slog.String("host", transport.Host),
		slog.String("setting", cli.AllowInsecureDatabaseFlag))
}

// isTerminal reports whether stdin and stderr are both character devices, so
// serve prompts only on a real terminal.
func isTerminal(stdin io.Reader, stderr io.Writer) bool {
	stdinFile, ok := stdin.(*os.File)
	if !ok {
		return false
	}

	stderrFile, ok := stderr.(*os.File)
	if !ok {
		return false
	}

	return isCharDevice(stdinFile) && isCharDevice(stderrFile)
}

// isCharDevice reports whether f is a character device.
func isCharDevice(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}

	return info.Mode()&os.ModeCharDevice != 0
}

// refuseDevEnvironment refuses a shell that holds DUSTPAN_DEV: the dev.env
// file of opendustpan dev sets it, and serve is for production.
func refuseDevEnvironment(lookup cli.LookupFunc) error {
	if _, held := lookup(devEnvVar); held {
		return errDevEnvironment
	}

	return nil
}

// ignoredForTrial reports whether env is a variable that a shell often exports
// for other commands or other tools. It does not show that the person set up
// serve, so it does not turn off the trial hint.
func ignoredForTrial(env string) bool {
	return env == adminTokenEnvVar || env == adminTokenFileEnvVar
}

// noSettings reports whether no setting of serve has a value from a flag, a
// variable or a configuration file. A key-encryption key in the variable
// counts as a setting.
func (f *serveFlags) noSettings(lookup cli.LookupFunc) bool {
	if hasValue(lookup, keyEnvVar) {
		return false
	}

	for _, r := range f.resolved {
		if r.Source == cli.SourceDefault || ignoredForTrial(r.Setting.Env) {
			continue
		}

		return false
	}

	return true
}

// hasValue reports whether the variable name has a value that is not blank.
func hasValue(lookup cli.LookupFunc, name string) bool {
	value, set := lookup(name)

	return set && strings.TrimSpace(value) != ""
}

// requireDecisions refuses a start with no key-encryption key and a start with
// no database, in this order, and reports only the first. Serve stops before
// it opens the database. Each error names one command that helps. A person at
// a terminal who set no setting of serve most likely wants a trial, so the
// error for a missing key names the dev command. The error for a missing
// database never does: the code reaches the database check only with a key,
// and a key is a setting of serve.
func (f *serveFlags) requireDecisions(terminal bool, lookup cli.LookupFunc) error {
	trial := terminal && f.noSettings(lookup)

	if !hasValue(lookup, keyEnvVar) && strings.TrimSpace(f.keyFile) == "" {
		if trial {
			return errNoKeyTrial
		}

		return errNoKey
	}

	if strings.TrimSpace(f.database) == "" {
		return errNoDatabase
	}

	return nil
}

// warnKeyNextToData logs a warning when the key file is next to the data: a
// backup of the data then holds the key too.
func (f *serveFlags) warnKeyNextToData(logger *slog.Logger, path string) {
	if cli.KeyNextToData(path, f.database, f.blobDir) {
		logger.Warn(
			"the key file is next to the data: a backup of the data holds the key too",
			slog.String("path", path),
		)
	}
}

// isTerminalWriter reports whether w is a character device, so serve gives
// the trial hint only to a person at a terminal.
func isTerminalWriter(w io.Writer) bool {
	file, ok := w.(*os.File)

	return ok && isCharDevice(file)
}

// directKeyWrapper returns the wrapper for the direct key-encryption key
// value when set. Present tells whether the value was set: without it serve
// falls back to the key file. It clears the variable after the read, so the
// key does not stay in memory that child processes inherit.
//
//nolint:ireturn // The caller keeps the wrapper as a secret.Wrapper port; absent without an error means no direct value.
func directKeyWrapper() (secret.Wrapper, bool, error) {
	raw, ok := os.LookupEnv(keyEnvVar)
	if !ok || strings.TrimSpace(raw) == "" {
		return nil, false, nil
	}

	if err := os.Unsetenv(keyEnvVar); err != nil {
		return nil, true, fmt.Errorf("%s: clear variable: %w", keyEnvVar, err)
	}

	key, err := decodeKeyOf(keyEnvVar, raw)
	if err != nil {
		return nil, true, err
	}

	wrapper, err := builtinWrapper(key)
	if err != nil {
		return nil, true, err
	}

	return wrapper, true, nil
}

// isDevKeyFile reports whether the file at path starts with the header line
// of opendustpan dev. It reads only as many bytes as the header has. A file
// that it cannot read is not a key of dev: the read of the key reports it.
func isDevKeyFile(path string) bool {
	head, err := readFileHead(path, len(devKeyHeader))

	return err == nil && string(head) == devKeyHeader
}

// readFileHead reads at most n bytes from the start of the file at path.
func readFileHead(path string, n int) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("open directory: %w", err)
	}

	head, readErr := readHeadOf(root, filepath.Base(path), n)
	closeErr := root.Close()

	if err := errors.Join(readErr, closeErr); err != nil {
		return nil, fmt.Errorf("read the head of the file: %w", err)
	}

	return head, nil
}

// readHeadOf reads at most n bytes from the start of the file name in root.
func readHeadOf(root *os.Root, name string, n int) ([]byte, error) {
	file, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open file: %w", err)
	}

	head, readErr := io.ReadAll(io.LimitReader(file, int64(n)))
	closeErr := file.Close()

	if err := errors.Join(readErr, closeErr); err != nil {
		return nil, fmt.Errorf("read file: %w", err)
	}

	return head, nil
}

// useKeyFile reads the key file at path with the owner-only rules and returns
// its wrapper. It logs one line with the path, never the key.
//
//nolint:ireturn // The caller keeps the wrapper as a secret.Wrapper port.
func useKeyFile(path string, logger *slog.Logger) (secret.Wrapper, error) {
	key, err := readKeyFile(path)
	if err != nil {
		// A key file of dev does not decode: the header line is not base64.
		// Name the real cause.
		if isDevKeyFile(path) {
			return nil, errDevKeyRefused
		}

		return nil, err
	}

	wrapper, wrapErr := builtinWrapper(key)
	if wrapErr != nil {
		return nil, wrapErr
	}

	logger.Info("using key-encryption key file", slog.String("path", path))

	return wrapper, nil
}

// builtinWrapper returns the built-in wrapper for key. Loaders already
// checked the size, so this fails only when the key is bad.
//
//nolint:ireturn // No key is impossible here, but the caller keeps the interface.
func builtinWrapper(key []byte) (secret.Wrapper, error) {
	wrapper, err := secret.NewBuiltinWrapper(key)
	if err != nil {
		// Unreachable: decodeKey already checked the size.
		return nil, fmt.Errorf("key-encryption key: %w", err)
	}

	return wrapper, nil
}

func (f *serveFlags) openAuditSinks(blobs blob.Store) (openedSinks, error) {
	policy, err := f.buildTLSPolicy()
	if err != nil {
		return openedSinks{}, err
	}

	return openAuditSinks(policy, f.auditSinks, blobs, os.LookupEnv, f.auditSinkRanges)
}

// serveWithStores opens the blob stores, wires the server and serves until
// ctx is done.
func (f *serveFlags) serveWithStores(
	ctx context.Context,
	st store,
	authn *identity.StaticTokens,
	wrapper secret.Wrapper,
	logger *slog.Logger,
) error {
	blobs, backupTarget, err := f.openBlobStores(ctx, logger)
	if err != nil {
		return err
	}

	defer closeLiveStore(ctx, logger, blobs)

	if backupTarget != nil {
		defer closeTargetStore(ctx, logger, backupTarget)
	}

	sinks, err := f.openAuditSinks(blobs)
	if err != nil {
		return err
	}

	defer func() {
		if closeErr := sinks.close(); closeErr != nil {
			logger.WarnContext(ctx, "close audit sinks", slog.String("error", closeErr.Error()))
		}
	}()

	stopHangup := sinks.reopenOnHangup(ctx, logger, f.app.files)
	defer stopHangup()

	opts, optErr := f.serverOptions(st, blobs, authn, wrapper, logger)
	if optErr != nil {
		return optErr
	}
	opts = append(opts, f.restoreOptions(ctx, logger, backupTarget)...)
	opts = append(opts, dustpan.WithAuditSinks(sinks.ship...), dustpan.WithDrainPeriod(f.drainPeriod))

	// After the start-up checks and before serving, write the start entry
	// and only then start the reloader: a start that fails its checks
	// writes no entry, and no reload entry comes before the start entry
	// (ADR 63 decision 10).
	reloads := &reloadMetrics{observe: nil}
	started := &startedReloader{stop: nil}

	opts = append(opts, dustpan.WithBeforeServe(f.beforeServe(ctx, st, logger, reloads, started)))

	// Serve binds the listen address itself and checks the bound address,
	// then passes the listener to the server.
	ln, err := f.listenChecked(ctx, logger)
	if err != nil {
		return err
	}

	defer closeServeListener(ctx, logger, ln)

	opts = append(opts, dustpan.WithListener(ln))

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		return fmt.Errorf("configure server: %w", err)
	}

	if f.app.drops != nil {
		f.app.drops.attach(srv.Metrics().AddLogSinkDropped)
	}

	reloads.observe = srv.Metrics().ObserveConfigReload

	defer started.Stop()

	// Run runs the start-up checks, including the key-encryption key check
	// (ADR 23), before it serves.
	if err := srv.Run(ctx); err != nil {
		return fmt.Errorf("run server: %w", err)
	}

	return nil
}

// openBlobStores opens the live blob store and the backup target. A backup
// target failure closes the live store, so no directory handle leaks. The two
// stores stay unnamed, as nonamedreturns requires; the first is the live
// store, the second is the backup target.
//
//nolint:revive,ireturn // Unnamed two-store result per nonamedreturns; adapters are chosen at runtime.
func (f *serveFlags) openBlobStores(
	ctx context.Context,
	logger *slog.Logger,
) (blob.Store, blob.Store, error) {
	blobs, err := f.openLiveBlobs(ctx, logger)
	if err != nil {
		return nil, nil, err
	}

	policy, policyErr := f.buildTLSPolicy()
	if policyErr != nil {
		closeLiveStore(ctx, logger, blobs)
		return nil, nil, policyErr
	}
	target, err := openBackupTarget(
		ctx,
		s3StoreConfig{
			raw:      f.backupTarget,
			endpoint: f.s3Endpoint,
			region:   f.s3Region,
			tls:      policy,
			formErr:  refuse("backup-target", errBackupTarget, nil),
		},
		logger,
	)
	if err != nil {
		closeLiveStore(ctx, logger, blobs)

		return nil, nil, err
	}

	return blobs, target, nil
}

// openLiveBlobs opens the live blob store from the serve storage flags.
//
//nolint:ireturn // The adapter is chosen at runtime, so the result must be an interface.
func (f *serveFlags) openLiveBlobs(ctx context.Context, logger *slog.Logger) (blob.Store, error) {
	f.warnUnusedS3Endpoint(ctx, logger)

	policy, err := f.buildTLSPolicy()
	if err != nil {
		return nil, err
	}
	cfg := blobOpenConfig{
		tls:      policy,
		database: f.database,
		dir:      f.blobDir,
		store:    f.blobStore,
		endpoint: f.s3Endpoint,
		region:   f.s3Region,
	}

	return openBlobs(ctx, cfg, logger)
}

// warnUnusedS3Endpoint warns when --s3-endpoint is set and neither
// --blob-store nor --backup-target is an s3:// address. Both flags use the
// endpoint.
func (f *serveFlags) warnUnusedS3Endpoint(ctx context.Context, logger *slog.Logger) {
	if strings.TrimSpace(f.s3Endpoint) == "" ||
		strings.HasPrefix(strings.TrimSpace(f.blobStore), "s3://") ||
		strings.HasPrefix(strings.TrimSpace(f.backupTarget), "s3://") {
		return
	}

	logger.WarnContext(ctx, "--s3-endpoint has no effect: --blob-store and --backup-target are not s3:// addresses",
		slog.String("blob_store", blobStoreKind(f.blobStore)))
}

// closeLiveStore closes the live blob store when it holds a directory
// handle, so dir: stores release their handle while S3 stores need no close.
func closeLiveStore(ctx context.Context, logger *slog.Logger, s blob.Store) {
	closer, ok := s.(io.Closer)
	if !ok {
		return
	}

	if err := closer.Close(); err != nil {
		logger.WarnContext(ctx, "close blob store", slog.String("error", err.Error()))
	}
}

// closeTargetStore closes the backup target when it holds a directory
// handle, so dir: targets release their handle while S3 targets need no close.
func closeTargetStore(ctx context.Context, logger *slog.Logger, s blob.Store) {
	closer, ok := s.(io.Closer)
	if !ok {
		return
	}

	if err := closer.Close(); err != nil {
		logger.WarnContext(ctx, "close backup target", slog.String("error", err.Error()))
	}
}

// logComponents logs the components of the process with the instance, and one
// line for each setting that no selected component reads. The settings stay
// set and the start goes on.
func (f *serveFlags) logComponents(ctx context.Context, logger *slog.Logger) error {
	set, err := dustpan.ParseComponents(f.components)
	if err != nil {
		return refuse("components", errComponents, err)
	}

	logger.LogAttrs(ctx, slog.LevelInfo, "instance",
		slog.String("instance_id", f.instanceID), slog.String("version_row_id", f.versionRowID()),
		slog.String("components", set.String()))

	for _, name := range cli.UnreadFlags(f.resolved, set.Strings()) {
		logger.LogAttrs(ctx, slog.LevelInfo, "setting has no effect: no selected component reads it",
			slog.String("key", name), slog.String("components", set.String()))
	}

	return nil
}

// limitOptions returns the NewServer options of the size limits, the plugin
// spools, the blob cache, the password hash memory budget and the checkpoint
// delta cutoff. checkFlags checked each value.
func (f *serveFlags) limitOptions() []dustpan.Option {
	return []dustpan.Option{
		dustpan.WithMaxCheckpointBytes(int(f.maxCheckpointBytes)),
		dustpan.WithMaxSecretBatchBytes(int(f.maxSecretBatchBytes)),
		dustpan.WithMaxStateBytes(f.maxStateBytes),
		dustpan.WithMaxBodyBytesInFlight(f.maxBodyBytesInFlight),
		dustpan.WithMaxPluginSpools(int(f.maxPluginSpools)),
		dustpan.WithMaxPluginSpoolsPerPrincipal(int(f.maxPluginSpoolsPerPrincipal)),
		dustpan.WithBlobCache(f.blobCacheBytes),
		dustpan.WithPasswordHashMemoryBudget(f.passwordHashBudget),
		dustpan.WithCheckpointDeltaCutoff(int(f.checkpointDeltaCutoff)),
	}
}

// serverOptions returns the NewServer options for the opened store, blob
// store, authenticator, key wrapper and logger, with the audit chain
// setting and the signed audit checkpoints.
func (f *serveFlags) serverOptions(
	st store,
	blobs blob.Store,
	authn *identity.StaticTokens,
	wrapper secret.Wrapper,
	logger *slog.Logger,
) ([]dustpan.Option, error) {
	proxies, parseErr := clientip.ParseList(f.trustedProxies)
	if parseErr != nil {
		return nil, refuse("trusted-proxies", errProxies, parseErr)
	}

	signIn, signInErr := f.signInOptions(os.LookupEnv)
	if signInErr != nil {
		return nil, signInErr
	}

	// check refused a bad value, so the parse fails only on a bug.
	chain, chainErr := audit.ParseChainSetting(f.auditChain)
	if chainErr != nil {
		return nil, refuse("audit-chain", errAuditChain, chainErr)
	}

	checkpoints, cpErr := f.checkpointOptions()
	if cpErr != nil {
		return nil, cpErr
	}

	// Defense in depth: the start check builds the policy too. This call stays so
	// that a caller of serverOptions alone cannot skip the refusal of a bad key.
	tlsPolicy, policyErr := f.buildTLSPolicy()
	if policyErr != nil {
		return nil, policyErr
	}

	opts := append([]dustpan.Option{
		dustpan.WithInstallation(namespace.InstallationName(f.installation)),
		dustpan.WithSecretWrapper(wrapper),
		dustpan.WithBlobStore(blobs),
		dustpan.WithAuthenticator(authn),
		dustpan.WithLogger(logger),
		dustpan.WithListenAddr(f.listen),
		dustpan.WithConsoleDir(f.consoleDir),
		dustpan.WithAllowedOrigins(splitList(f.origins)...),
		dustpan.WithConsoleHeaders(f.consoleHeaders()),
		dustpan.WithTrustedProxies(proxies...),
		dustpan.WithTrustedProxyHeader(f.trustedProxyHeader),
		dustpan.WithTLS(f.tlsCert, f.tlsKey),
		dustpan.WithTLSPolicy(tlsPolicy),
		dustpan.WithPublicURL(f.publicURL),
		dustpan.WithIssuerBaseURL(f.issuerBaseURL),
		dustpan.WithVersion(version),
		dustpan.WithDisablePulumiJournaling(f.disablePulumiJournaling),
		dustpan.WithAuditChain(chain),
		dustpan.WithSoftDeleteRetention(f.retention),
		dustpan.WithRetention(f.jobRetention),
		// The flag --ip-allowlists is the static lock of the switch ipAllowlist.enabled:
		// the static layer of the settings resource carries it, not an option.
		dustpan.WithInstanceID(f.instanceID),
		dustpan.WithInstanceName(f.instanceName),
	}, append(append(f.limitOptions(), signIn...), checkpoints...)...)

	tail, tailErr := f.storeOptions(st)
	if tailErr != nil {
		return nil, tailErr
	}

	return append(append(opts, tail...), builtinStoreOption(st)), nil
}

// publicOnly returns the value of --egress-public-only for egress.CheckModelURL
// and egress.CheckModelAddrs: with it, a private range is denied also when the
// allowlist of model URLs has a rule for it.
func (f *serveFlags) publicOnly() egress.PublicOnly {
	return egress.PublicOnly(f.egressPublicOnly)
}

// gitHostOptions returns the option of the address ranges that a connection to
// a Git host may reach. check refused a bad value, so the parse fails only on a
// bug.
func (f *serveFlags) gitHostOptions() ([]dustpan.Option, error) {
	ranges, err := parseRanges("git-host-allowed-ranges", f.gitHostAllowedRanges)
	if err != nil {
		return nil, err
	}

	return []dustpan.Option{dustpan.WithGitHostAllowedRanges(ranges...)}, nil
}

// casOptions returns the option of the address ranges that a connection to a CAS
// server may reach. checkEgressFlags refused a bad value, so the parse fails only
// on a bug.
func (f *serveFlags) casOptions() ([]dustpan.Option, error) {
	if f.runsNoAPI() {
		return nil, nil
	}

	ranges, err := parseRanges("cas-allowed-ranges", f.casAllowedRanges)
	if err != nil {
		return nil, err
	}

	return []dustpan.Option{dustpan.WithCASAllowedRanges(ranges...)}, nil
}

// headerKeyOptions returns the option of the address ranges that a connection
// to the key URL of a trusted header may reach. checkEgressFlags refused a bad
// value, so the parse fails only on a bug.
func (f *serveFlags) headerKeyOptions() ([]dustpan.Option, error) {
	if f.runsNoAPI() {
		return nil, nil
	}

	ranges, err := parseRanges("header-allowed-ranges", f.headerAllowedRanges)
	if err != nil {
		return nil, err
	}

	return []dustpan.Option{dustpan.WithHeaderAllowedRanges(ranges...)}, nil
}

// storeOptions returns the options of the components, the Git host and CAS ranges,
// the settings resource, the sink ports and the installation kind.
func (f *serveFlags) storeOptions(st store) ([]dustpan.Option, error) {
	set, err := dustpan.ParseComponents(f.components)
	if err != nil {
		return nil, refuse("components", errComponents, err)
	}

	gitHostOpts, err := f.gitHostOptions()
	if err != nil {
		return nil, err
	}

	casOpts, err := f.casOptions()
	if err != nil {
		return nil, err
	}

	headerKeyOpts, err := f.headerKeyOptions()
	if err != nil {
		return nil, err
	}

	opts := append([]dustpan.Option{dustpan.WithComponents(set)}, gitHostOpts...)
	opts = append(opts, casOpts...)
	opts = append(opts, headerKeyOpts...)

	wiring, wireErr := f.settingsWiring(st)
	if wireErr != nil {
		return nil, wireErr
	}

	opts = append(opts, wiring.options...)
	f.settingsSync = wiring.sync

	ports, err := f.sinkPorts()
	if err != nil {
		return nil, err
	}
	opts = append(opts, dustpan.WithSinkPorts(ports), dustpan.WithInstallationKind(f.kind()))

	return opts, nil
}

// builtinStoreOption sets every store option from the opened store st.
func builtinStoreOption(st store) dustpan.Option {
	return dustpan.WithBuiltinStore(st.builtin())
}

// sinkPorts parses --destination-ports: whole port numbers, separated by
// commas. It returns an error that names the flag for an item that is not a
// port, and never repeats the value.
func (f *serveFlags) sinkPorts() (egress.Ports, error) {
	return parseSinkPorts(f.destinationPorts)
}

// parseSinkPorts parses the value of --destination-ports.
func parseSinkPorts(value string) (egress.Ports, error) {
	var extra []int

	for _, item := range splitList(value) {
		port, err := strconv.Atoi(item)
		if err != nil {
			return egress.Ports{}, refuse("destination-ports", errDestinationPorts, nil)
		}

		extra = append(extra, port)
	}

	ports, err := egress.NewPorts(extra...)
	if err != nil {
		return egress.Ports{}, refuse("destination-ports", errDestinationPorts, nil)
	}

	return ports, nil
}

// blobOpenConfig holds the live blob store settings of serve.
type blobOpenConfig struct {
	tls      tlspolicy.Policy
	database string
	dir      string
	store    string
	endpoint string
	region   string
}

// openBlobs opens the live blob store. A store of fs (the default) opens the
// state content directory. An s3://<bucket>[/<prefix>] store opens S3-compatible
// storage with the probe of ADR 31, so serve fails at start when the store
// ignores conditional writes. Anything else names --blob-store.
//
//nolint:ireturn // The adapter is chosen at runtime, so the result must be an interface.
func openBlobs(ctx context.Context, cfg blobOpenConfig, logger *slog.Logger) (blob.Store, error) {
	trimmed := strings.TrimSpace(cfg.store)
	if trimmed == "" || trimmed == "fs" {
		return openFSBlobs(cfg.database, cfg.dir)
	}

	if strings.HasPrefix(trimmed, "s3://") {
		return openS3Store(ctx, s3StoreConfig{
			raw:      trimmed,
			endpoint: cfg.endpoint,
			region:   cfg.region,
			tls:      cfg.tls,
			formErr:  refuse("blob-store", errBlobStore, nil),
		}, logger)
	}

	return nil, refuse("blob-store", errBlobStore, nil)
}

// openFSBlobs creates the state content directory and opens it.
//
//nolint:ireturn // The caller keeps the store as a blob.Store.
func openFSBlobs(database, flagDir string) (blob.Store, error) {
	blobDir := cli.DefaultBlobDir(database, flagDir)

	if err := os.MkdirAll(blobDir, blobDirPerm); err != nil {
		return nil, refuse("blob-dir", errDirectory, err)
	}

	blobs, err := blobfs.Open(blobDir)
	if err != nil {
		return nil, refuse("blob-dir", errDirectory, err)
	}

	return blobs, nil
}

// parseS3Target splits an s3://<bucket>[/<prefix>] value into its bucket and
// prefix. The prefix keeps no leading or trailing slash. The two strings stay
// unnamed, as nonamedreturns requires; the first is the bucket, the second is
// the prefix. A bad value wraps formErr, so the live blob store names
// --blob-store and the backup target names --backup-target.
//
//nolint:revive // Unnamed two-string result per nonamedreturns; order is documented.
func parseS3Target(raw string, formErr error) (string, string, error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(raw), "s3://")
	if !ok {
		return "", "", formErr
	}

	bucket, prefix, _ := strings.Cut(strings.TrimSpace(rest), "/")

	bucket = strings.TrimSpace(bucket)
	prefix = strings.Trim(strings.TrimSpace(prefix), "/")

	if bucket == "" || strings.Contains(bucket, " ") {
		return "", "", formErr
	}

	if prefix != "" {
		if _, err := blob.ParseKey(prefix); err != nil {
			return "", "", formErr
		}
	}

	return bucket, prefix, nil
}

// resolveS3Region returns region, or the default for AWS when empty.
func resolveS3Region(region string) string {
	if trimmed := strings.TrimSpace(region); trimmed != "" {
		return trimmed
	}

	return defaultS3Region
}

// checkS3Endpoint rejects an endpoint that is not an http(s) URL with a host,
// and one with user information, a query or a fragment.
func checkS3Endpoint(endpoint string) error {
	trimmed := strings.TrimSpace(endpoint)
	if trimmed == "" {
		return nil
	}

	// Defense in depth: the resolve of the settings refuses user information, a
	// query and a fragment too, and so does the S3 store. This check stays
	// because it does not rely on them: the endpoint goes in log lines and in
	// the errors of the store.
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || strings.ContainsAny(trimmed, "?#") ||
		parsed.Scheme != schemeHTTP && parsed.Scheme != schemeHTTPS {
		return refuse("s3-endpoint", errS3Endpoint, nil)
	}

	return nil
}

// warnPlainHTTP logs a warning for a plain http:// endpoint, so the operator
// knows state content travels without TLS.
func warnPlainHTTP(ctx context.Context, logger *slog.Logger, endpoint string) {
	if logger == nil {
		return
	}

	trimmed := strings.TrimSpace(endpoint)
	if trimmed == "" {
		return
	}

	if strings.HasPrefix(strings.ToLower(trimmed), "http://") {
		logger.WarnContext(ctx, "s3 endpoint uses plain HTTP", slog.String("endpoint", trimmed))
	}
}

// s3StoreConfig holds the s3:// value and S3 settings of openS3Store.
// formErr wraps a bad s3:// value, so the live blob store names --blob-store
// and the backup target names --backup-target.
type s3StoreConfig struct {
	tls      tlspolicy.Policy
	raw      string
	endpoint string
	region   string
	formErr  error
}

// openS3Store builds a blob.Store from the s3:// form for the live blob store
// and for the backup target. Credentials come from AWS_ACCESS_KEY_ID,
// AWS_SECRET_ACCESS_KEY and AWS_SESSION_TOKEN only: a missing variable names
// the variable. The open probes conditional writes, so serve fails at start
// with the probe error. A bad s3:// value wraps the config form error, so the
// caller names the flag it parsed. No error holds a credential.
//
//nolint:ireturn // The adapter is chosen at runtime, so the result must be an interface.
func openS3Store(ctx context.Context, cfg s3StoreConfig, logger *slog.Logger) (blob.Store, error) {
	bucket, prefix, parseErr := parseS3Target(cfg.raw, cfg.formErr)
	if parseErr != nil {
		return nil, parseErr
	}

	if endpointErr := checkS3Endpoint(cfg.endpoint); endpointErr != nil {
		return nil, endpointErr
	}

	creds, credErr := blobs3.LoadCredentials(os.LookupEnv)
	if credErr != nil {
		return nil, credErr
	}

	warnPlainHTTP(ctx, logger, cfg.endpoint)

	signer := &blobs3.Signer{
		Bucket:      bucket,
		Region:      resolveS3Region(cfg.region),
		Endpoint:    strings.TrimSpace(cfg.endpoint),
		Credentials: creds,
		Now:         nil,
	}

	store, err := blobs3.Open(ctx, signer, prefix, s3HTTPClient(cfg.tls), blobs3.WithLogger(logger))
	if err != nil {
		return nil, err
	}

	return store, nil
}

// openBackupTarget opens the backup target in raw as a blob store. Empty
// means no backup target is configured: it returns nil without an error. A
// dir:/path target opens the local directory, creating it owner-only, as a
// backup holds sealed OpenTofu state. An s3://<bucket>[/<prefix>]
// target opens S3-compatible storage with the same constructor as the live
// blob store. Anything else is an error that shows the allowed forms.
//
//nolint:nilnil,ireturn // No target without an error means backups stay off; the adapter is chosen at runtime.
func openBackupTarget(
	ctx context.Context,
	cfg s3StoreConfig,
	logger *slog.Logger,
) (blob.Store, error) {
	trimmed := strings.TrimSpace(cfg.raw)
	if trimmed == "" {
		return nil, nil
	}

	if strings.HasPrefix(trimmed, "s3://") {
		cfg.raw = trimmed
		return openS3Store(ctx, cfg, logger)
	}

	dir, ok := strings.CutPrefix(trimmed, "dir:")
	if !ok || strings.TrimSpace(dir) == "" {
		return nil, cfg.formErr
	}

	dir = strings.TrimSpace(dir)

	if err := os.MkdirAll(dir, blobDirPerm); err != nil {
		return nil, refuse("backup-target", errDirectory, err)
	}

	target, err := blobfs.Open(dir)
	if err != nil {
		return nil, refuse("backup-target", errDirectory, err)
	}

	return target, nil
}

// backupOptions returns the NewServer backup option for the opened target, or
// none when no backup target is configured. WithBackupTarget is the only way
// the target gets in: no request field, header or query value sets it.
func (f *serveFlags) backupOptions(target blob.Store) []dustpan.Option {
	if target == nil {
		return nil
	}

	return []dustpan.Option{dustpan.WithBackupTarget(target, strings.TrimSpace(f.backupTarget))}
}

// restoreOptions returns the backup option and the dev backup options, and
// writes the warning of a start with the dev backup flag.
func (f *serveFlags) restoreOptions(ctx context.Context, logger *slog.Logger, target blob.Store) []dustpan.Option {
	f.warnDevBackups(ctx, logger)

	return append(f.backupOptions(target), f.devBackupOptions()...)
}

// warnDevBackups writes the one warning of each start with the flag that lets
// a production installation restore a backup of a dev installation.
func (f *serveFlags) warnDevBackups(ctx context.Context, logger *slog.Logger) {
	if !f.allowDevBackups {
		return
	}

	logger.WarnContext(ctx, "This server lets a production installation restore a backup of a dev installation. "+
		"A restore deletes the dev users and their data. We do not recommend this.",
		slog.String("flag", "--"+cli.UnsafeAllowDevBackupsFlag))
}

// devBackupOptions returns the NewServer options for a dev backup in a
// production installation. The flag is the only source of the setting: it has
// no variable and no configuration file key. The hint names the flag in code
// quotes for the refusal text.
func (f *serveFlags) devBackupOptions() []dustpan.Option {
	return []dustpan.Option{
		dustpan.WithAllowDevBackups(f.allowDevBackups),
		dustpan.WithAllowDevHint("`--" + cli.UnsafeAllowDevBackupsFlag + "`"),
	}
}

// checkTLSFlags requires both TLS files or none. It names the missing one,
// so the operator knows which flag to set or clear.
func checkTLSFlags(certFile, keyFile string) error {
	switch {
	case certFile == "" && keyFile == "":
		return nil
	case certFile == "":
		return errTLSCertMissing
	case keyFile == "":
		return errTLSKeyMissing
	default:
		return nil
	}
}

// checkLogFlags rejects an unknown log level or format. It names the flag,
// so the operator knows which flag to fix.
func checkLogFlags(level, format string) error {
	switch normalizeLogLevel(level) {
	case "debug", "info", "warn", "error":
	default:
		return refuse("log-level", errLogLevel, nil)
	}

	switch normalizeLogLevel(format) {
	case "json", "text":
	default:
		return refuse("log-format", errLogFormat, nil)
	}

	return nil
}

// normalizeLogLevel trims and lowers a log setting, so flags and the
// environment match the same values.
func normalizeLogLevel(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// closeAppLog flushes and closes the application log sinks. The sinks are
// closing, so a failure goes to stderr.
func closeAppLog(ctx context.Context, app *appLog, stderr io.Writer) {
	if err := app.close(ctx); err != nil {
		writeErrorLine(stderr, "opendustpan: close log sinks", err)
	}
}

// logLevelOf answers the slog level of a log level setting that
// checkLogFlags accepted. An unknown value answers info.
func logLevelOf(setting string) slog.Level {
	switch normalizeLogLevel(setting) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// appLogFor builds the application logger and its sinks from the log
// flags. Without --log-sink it writes to stderr, as serve always did.
func (f *serveFlags) appLogFor(stderr io.Writer) (appLog, error) {
	if err := checkLogFlags(f.logLevel, f.logFormat); err != nil {
		return appLog{}, err
	}

	policy, policyErr := f.buildTLSPolicy()
	if policyErr != nil {
		return appLog{}, policyErr
	}
	return newAppLog(f.logSinks, logLevelOf(f.logLevel), f.logFormat, stderr, sinkEnv{
		tls:    policy,
		lookup: os.LookupEnv, ranges: f.auditSinkRanges,
	})
}

// store is the opened built-in store chosen by --database.
type store interface {
	dustpan.StorePorts
	close()
	builtin() *dustpan.BuiltinStore
}

// openedStore wraps the built-in store with the close of the binary.
type openedStore struct {
	*dustpan.BuiltinStore
}

// close closes the store and writes a warning when the close fails.
func (s openedStore) close() {
	if err := s.Close(); err != nil {
		warnCloseDatabase(os.Stderr, err)
	}
}

// warnCloseDatabase writes the warning of a failed close of the database
// to w, through the guard that escapes hidden runes.
func warnCloseDatabase(w io.Writer, err error) {
	slog.New(logguard.New(slog.NewTextHandler(w, nil))).Warn("close database", slog.String("error", err.Error()))
}

// builtin answers the handle that the server options need.
func (s openedStore) builtin() *dustpan.BuiltinStore { return s.BuiltinStore }

// openMode says whether openStore applies the pending migrations.
type openMode int

const (
	// openMigrate applies the pending migrations, as serve does at start.
	openMigrate openMode = iota
	// openNoMigrate applies none and refuses a database with a pending
	// migration.
	openNoMigrate
)

// openStore opens the persistence adapter that --database names. Only serve,
// dev, dev reset and host create-temp-admin call it: serve and dev run the
// server, dev reset makes the schema of a dev database again, and
// host create-temp-admin recovers a lost administrator through the database,
// after its off switch and the recovery mode allow it. Every other command
// is a client of the REST API. The gate test swaps it for a function that
// fails the test, so a future client command that opens a store fails the
// test. The mode says whether Open applies pending migrations: serve
// applies them, and the host command applies none and refuses a database
// with a pending migration. The kind is the installation kind of the
// command: the opener refuses a database that another kind claimed before it
// applies a migration. An empty kind makes no check.
//
//nolint:gochecknoglobals // The gate test swaps the opener, so it is a variable.
var openStore = func(
	ctx context.Context, database string, logger *slog.Logger, mode openMode, kind installation.Kind,
	extra ...dustpan.StoreOption,
) (store, error) {
	opts := append([]dustpan.StoreOption{
		dustpan.WithStoreLogger(logger),
		dustpan.WithStoreBinaryVersion(version),
		dustpan.WithStoreInstallationKind(kind),
	}, extra...)
	if mode == openNoMigrate {
		opts = append(opts, dustpan.WithoutStoreMigrate())
	}

	opened, err := dustpan.OpenStore(ctx, database, opts...)
	if err != nil {
		if errors.Is(err, dustpan.ErrStoreFailoverSetting) {
			return nil, fmt.Errorf("open postgres store: %s: %w", errcode.StoreFailoverSettingInvalid, err)
		}
		if errors.Is(err, dustpan.ErrStoreServerVersion) {
			return nil, fmt.Errorf("open postgres store: %s: %w", errcode.StoreServerVersionUnsupported, err)
		}

		return nil, err
	}

	warnDevBuild(ctx, logger, opened)

	return openedStore{opened}, nil
}

// appliedMigrationsReader reads the minimum binary versions of an open store.
type appliedMigrationsReader interface {
	AppliedMinimumBinaryVersions(ctx context.Context) ([]string, error)
}

// warnDevBuild logs a warning when a dev build opens a schema that records a
// minimum binary version. A dev build counts as newer than every release, so
// the minimum never refuses it.
func warnDevBuild(ctx context.Context, logger *slog.Logger, s appliedMigrationsReader) {
	if !dustpan.IsDevBuildVersion(version) {
		return
	}

	minimums, err := s.AppliedMinimumBinaryVersions(ctx)
	if err != nil {
		logger.WarnContext(ctx, "read the minimum binary version of the database schema",
			slog.String("error", err.Error()))

		return
	}

	minimum, err := dustpan.HighestMinimumBinaryVersion(minimums)
	if err != nil || minimum == "" {
		return
	}

	logger.WarnContext(ctx, "dev build ignores the minimum binary version of the database schema",
		slog.String("binary_version", version), slog.String("schema_minimum", minimum))
}

// minRetention is the shortest soft-delete retention the server accepts.
const minRetention = dustpan.MinSoftDeleteRetention

// parseRetention parses the soft-delete retention: a Go duration of at least
// one hour (ADR 47, decision 2). There is no maximum.
func parseRetention(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil || d < minRetention {
		return 0, refuse("soft-delete-retention", errRetention, nil)
	}

	return d, nil
}

// checkLimits refuses a size limit, a count or a password hash budget out of
// its range. It keeps the checked hash budget in f.passwordHashBudget.
func (f *serveFlags) checkLimits() error {
	sizeLimits := []int64{
		f.maxCheckpointBytes,
		f.maxSecretBatchBytes,
		f.maxStateBytes,
		f.maxBodyBytesInFlight,
		f.blobCacheBytes,
	}

	if err := checkSizeFlags(sizeLimits); err != nil {
		return err
	}

	if err := checkCountFlags(f.checkpointDeltaCutoff, f.maxPluginSpools, f.maxPluginSpoolsPerPrincipal); err != nil {
		return err
	}

	budget, err := hashBudgetOf(f.passwordHashBudgetKiB)
	if err != nil {
		return err
	}

	f.passwordHashBudget = budget

	return nil
}

// errHashBudget reports a password hash memory budget out of its range.
var errHashBudget = fmt.Errorf(
	"--password-hash-memory-budget-kib must be from %d to %d: set a value in that range, or leave it out for %d",
	localuser.MinHashMemoryBudgetKiB, uint32(math.MaxUint32), localuser.DefaultHashMemoryBudgetKiB,
)

// hashBudgetOf returns kib as the budget of the password hashes. It returns
// errHashBudget unless kib is from localuser.MinHashMemoryBudgetKiB to the
// largest uint32, so one hash at the highest memory cost always fits and the
// value converts with no overflow.
func hashBudgetOf(kib int64) (uint32, error) {
	// Defense in depth: argon2id.NewBudget refuses a budget below the floor
	// too; this check stays so that serve stops with an error that names the
	// flag before it opens a store, and it does not rely on that check.
	if kib < localuser.MinHashMemoryBudgetKiB || kib > math.MaxUint32 {
		return 0, errHashBudget
	}

	return uint32(kib), nil
}

// checkSizeFlags rejects a negative large-body limit. Zero means the default,
// so only negative values fail.
func checkSizeFlags(limits []int64) error {
	for _, n := range limits {
		if n < 0 {
			return errSizeLimit
		}
	}

	return nil
}

func splitList(s string) []string {
	var out []string

	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}

	return out
}

// loadKeyEncryptionKey reads the key-encryption key from DUSTPAN_KEY_ENCRYPTION_KEY
// (base64) or from the file in DUSTPAN_KEY_ENCRYPTION_KEY_FILE. The direct
// value wins when both settings are present. It returns nil without an error
// when neither setting is present: the server may start without a key while
// the database holds no wrapped key. It clears DUSTPAN_KEY_ENCRYPTION_KEY
// from the process environment after the read, so the key does not stay in
// memory that child processes inherit.
func loadKeyEncryptionKey() ([]byte, error) {
	if raw, ok := os.LookupEnv(keyEnvVar); ok && strings.TrimSpace(raw) != "" {
		// Defense in depth: the serve hook (clearSensitiveEnv) clears this
		// variable too, after the start. This clear stays so that the key leaves
		// the environment at the read, for a caller that runs before the hook or
		// never reaches it. It does not rely on the hook.
		if err := os.Unsetenv(keyEnvVar); err != nil {
			return nil, fmt.Errorf("%s: clear variable: %w", keyEnvVar, err)
		}

		return decodeKeyOf(keyEnvVar, raw)
	}

	return loadKeyEncryptionKeyFrom(os.LookupEnv)
}

// loadKeyEncryptionKeyFrom reads the key-encryption key with lookup instead
// of the process environment, so tests stay hermetic.
func loadKeyEncryptionKeyFrom(lookup func(key string) (string, bool)) ([]byte, error) {
	if raw, ok := lookup(keyEnvVar); ok && strings.TrimSpace(raw) != "" {
		return decodeKeyOf(keyEnvVar, raw)
	}

	if path, ok := lookup(keyFileEnvVar); ok && strings.TrimSpace(path) != "" {
		return readKeyFile(strings.TrimSpace(path))
	}

	return nil, nil
}

// decodeKey decodes a base64 key-encryption key and checks its size. The error
// holds no part of the key.
func decodeKey(raw string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("not valid base64: %w", err)
	}

	if _, err := secret.NewBuiltinWrapper(key); err != nil {
		return nil, fmt.Errorf("check the key: %w", err)
	}

	return key, nil
}

// decodeKeyOf is decodeKey for the key of the setting name.
func decodeKeyOf(name, raw string) ([]byte, error) {
	key, err := decodeKey(raw)
	if err != nil {
		return nil, refuse(name, errKeyEncryption, err)
	}

	return key, nil
}

// readKeyFile reads a base64 key-encryption key from the file at path. The
// file must not be readable by group or others, so the key does not leak
// through shared directories or backups.
func readKeyFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, refuse(keyFileEnvVar, cli.ErrFileRead, err)
	}

	if perm := info.Mode().Perm(); perm&keyFilePrivateBits != 0 {
		return nil, refuse(keyFileEnvVar, cli.ErrFileMode, errKeyFilePermissions)
	}

	raw, err := os.ReadFile(path) //nolint:gosec // The operator names the key file through the environment.
	if err != nil {
		return nil, refuse(keyFileEnvVar, cli.ErrFileRead, err)
	}

	return decodeKeyOf(keyFileEnvVar, string(raw))
}

// writeErrorLine writes "<prefix>: <error text>" and a newline to w. The
// error text can hold a value from outside the process, such as a path from
// a flag, so a raw CR or LF could forge a second line. writeErrorLine
// escapes each hidden rune of the error text as visible text, for example
// "\n", and writes a backslash as two, so a reader can tell an escaped line
// feed from a backslash and an "n".
//
// Two kinds of error keep line breaks that the program makes:
//
//   - The usage error (see usageOf): writeErrorLine escapes only its
//     message and then writes the usage text, which is fixed program text,
//     as it is.
//   - An errors.Join result (see joinParts): writeErrorLine writes each part
//     on its own line, and escapes each part. Each line starts with
//     "<prefix>: ", which is fixed program text, so a part whose text starts
//     like a log record cannot make a line that reads as one. It does this
//     for nested joins too, to a depth of maxJoinDepth.
//
// Any other error, a wrapped usage error or a wrapped join included, is one
// escaped line. A part of a join that is the usage error is escaped too.
//
// Defense in depth: each call site quotes its values with %q too; this
// escape stays so that one call site that does not quote is not enough to
// forge a line.
//
// A failed write of the line is not reported: nothing is left to report it
// to.
func writeErrorLine(w io.Writer, prefix string, err error) {
	// Each line starts with the prefix: a part cannot start a line with
	// text from outside.
	text := strings.Join(errorLines(err, 0), "\n"+prefix+": ")

	if message, ok := usageOf(err); ok {
		text = errUsage.Error()
		if message != "" {
			text = logguard.EscapeLine(message) + "\n" + text
		}
	}

	if _, werr := fmt.Fprintln(w, prefix+":", text); werr != nil {
		return
	}
}

// maxJoinDepth bounds the nested joins that writeErrorLine writes as lines.
// A deeper join is one escaped line.
const maxJoinDepth = 8

// errorLines answers the lines of err: one escaped line for each part of a
// join (see joinParts), else one escaped line for all of err.
func errorLines(err error, depth int) []string {
	if depth < maxJoinDepth {
		if parts, ok := joinParts(err); ok {
			lines := make([]string, 0, len(parts))

			for _, part := range parts {
				lines = append(lines, errorLines(part, depth+1)...)
			}

			return lines
		}
	}

	return []string{logguard.EscapeLine(err.Error())}
}

// joinError is the error that errors.Join makes: it has the parts.
type joinError interface {
	error
	Unwrap() []error
}

// joinParts answers the parts of err when err is a join of errors that no
// other error wraps: the text of err must be the texts of its parts with a
// line feed between each two. A wrapped join adds text that can hold a
// value from outside, so it answers false for it, and for any other error.
func joinParts(err error) ([]error, bool) {
	join, found := errors.AsType[joinError](err)
	if !found {
		return nil, false
	}

	parts := join.Unwrap()
	texts := make([]string, 0, len(parts))

	for _, part := range parts {
		// A custom error can answer a nil part, and its Error method would
		// panic in the printer: such an error is one escaped line.
		if part == nil {
			return nil, false
		}

		texts = append(texts, part.Error())
	}

	// Defense in depth: errors.Join answers nil for no parts, so no join
	// with no parts reaches this check today. The check stays so that a
	// custom error with no parts and an empty text is never split.
	if len(parts) == 0 || strings.Join(texts, "\n") != err.Error() {
		return nil, false
	}

	return parts, true
}

// blobStoreKind returns the kind of the --blob-store value for a log record:
// "fs" when the value is empty, "dir" for a dir: address, else "other". It
// never returns the value, which can hold a key or a control character.
func blobStoreKind(v string) string {
	v = strings.TrimSpace(v)

	switch {
	case v == "":
		return "fs"
	case strings.HasPrefix(v, "dir:"):
		return "dir"
	default:
		return "other"
	}
}

// parseRanges parses the address ranges of the setting name. A refusal names
// the item by its position.
func parseRanges(name, value string) ([]netip.Prefix, error) {
	items := splitList(value)

	ranges, err := egress.ParseAllowedRanges(items)
	if err != nil {
		return nil, refuseItem(name, errRanges, err, items, func(item string) bool {
			_, itemErr := egress.ParseAllowedRanges([]string{item})

			return itemErr == nil
		})
	}

	return ranges, nil
}

// checkEgressFlags stops the start for a range of a Git host, of a CAS server or
// of a trusted-header key URL, or a value of the profile provider settings that
// does not parse.
func (f *serveFlags) checkEgressFlags() error {
	// Workers also connect to Git hosts. Only the API contacts CAS servers.
	if _, err := parseRanges("git-host-allowed-ranges", f.gitHostAllowedRanges); err != nil {
		return err
	}

	f.passed("git-host-allowed-ranges")

	if !f.runsNoAPI() {
		if _, err := parseRanges("cas-allowed-ranges", f.casAllowedRanges); err != nil {
			return err
		}

		f.passed("cas-allowed-ranges")

		if _, err := parseRanges("header-allowed-ranges", f.headerAllowedRanges); err != nil {
			return err
		}

		f.passed("header-allowed-ranges")
	}

	if err := checkProviderSettings(f.profileProviderNetworks, f.profileCACertificates); err != nil {
		return err
	}

	f.passed("profile-provider-networks", "profile-ca-certificates")

	return nil
}

// checkProviderSettings stops the start for a value of the profile provider
// settings that does not parse. The message names the flag and never holds
// the value.
func checkProviderSettings(networks, cas string) error {
	if err := providernet.CheckNetworks(networks); err != nil {
		return refuseItem("profile-provider-networks", errNetworks, err, strings.Split(networks, ";"),
			func(item string) bool { return providernet.CheckNetworks(item) == nil })
	}

	if _, err := providernet.ParseCACertificates(cas); err != nil {
		return refuse("profile-ca-certificates", errCACertificates, err)
	}

	return nil
}
