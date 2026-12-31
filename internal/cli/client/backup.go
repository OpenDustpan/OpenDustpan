package client

// Backup subcommand of the installation API (ADR 30 decision 10): a client
// of POST /api/dustpan/v1/backups and GET /api/dustpan/v1/backups/{id} (ADR 17).
//
//	opendustpan backup --server https://dustpan.example [--ca-file ca.pem]
//
// The command starts a backup, waits until it leaves running, and prints
// the ID, the state and the SQL size. The access token comes from
// DUSTPAN_ADMIN_TOKEN or from the file in DUSTPAN_ADMIN_TOKEN_FILE, never
// from a flag. When the setting holds several tokens, the command uses the
// first one. A TLS
// server is trusted through the system store with an optional --ca-file
// bundle. The exit code is 0 on a succeeded backup and 1 on a failed
// backup or an error.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/servertext"
	"opendustpan.org/opendustpan/pkg/backup"
)

const (
	// AdminTokenEnvVar holds the access token the backup command sends.
	// It is read from the environment only, never from a flag. The value
	// is the name of the setting, not a credential.
	AdminTokenEnvVar = "DUSTPAN_ADMIN_TOKEN" //nolint:gosec // The value names the setting; it holds no credential.
	// BackupServerEnvVar sets the default --server value.
	BackupServerEnvVar = "DUSTPAN_SERVER"
	// backupPollInterval sets how often the command reads the backup row
	// while it runs.
	backupPollInterval = 200 * time.Millisecond
	// backupRequestTimeout bounds one backup API request.
	backupRequestTimeout = 30 * time.Second
	// MaxClientBodyBytes caps one installation API answer a client command
	// reads: 1 MiB, far above the small JSON documents the routes answer. A
	// hostile or broken server cannot grow the client without bound.
	MaxClientBodyBytes = 1 << 20
	// MaxManifestAnswerBytes caps the answer of a read that embeds the full
	// backup manifest. The manifest lists each blob of the backup with its
	// key, size and checksum, about 200 bytes for each blob, and the server
	// sets no limit on the blob count. 64 MiB holds about 300,000 blobs and
	// still stops a hostile or broken server.
	MaxManifestAnswerBytes = servertext.MaxAnswer
)

// Sentinel errors of the backup subcommand. Each error text names what
// failed and the one command that helps.
var (
	// ErrBackupNeedsServer reports a backup run without --server.
	ErrBackupNeedsServer = errors.New("backup needs --server")
	// ErrBackupCheckNeedsServer reports a backup check run without --server.
	ErrBackupCheckNeedsServer = errors.New("backup check needs --server")
	// ErrUpgradeCheckNeedsServer reports an upgrade check run without
	// --server.
	ErrUpgradeCheckNeedsServer = errors.New("upgrade check needs --server")
	// ErrBackupFailed reports a backup that left running without success.
	ErrBackupFailed = errors.New("backup failed")
	// ErrBackupNoToken reports a backup run without an admin token.
	ErrBackupNoToken = errors.New("no admin token is set")
	// ErrBackupNoCA reports a CA bundle with no certificate.
	ErrBackupNoCA = errors.New("no certificate found")
	// ErrBackupTransport reports a backup HTTP transport of another type.
	ErrBackupTransport = errors.New("backup HTTP transport is not an *http.Transport")
	// ErrBackupStart reports a backup that never started.
	ErrBackupStart = errors.New("start backup failed")
	// ErrBackupRead reports a backup row that never arrived.
	ErrBackupRead = errors.New("read backup failed")
	// ErrResponseTooLarge reports a server answer above the cap of the read:
	// MaxClientBodyBytes, or MaxManifestAnswerBytes for a manifest.
	// The body may come from a hostile or broken server, so the client
	// refuses it instead of growing without bound.
	ErrResponseTooLarge = errors.New("server answered more data than the client reads")
)

// rerunHelp names the one command that helps after a backup error: the
// same backup command against the same server.
const rerunHelp = "run opendustpan backup --server %s again"

// backupResumeHelp says what to do when the command cannot read a backup that
// started: the server continues the backup on its own, for example after a
// restart, so a second run is not needed. The operator reads the state of the
// backup instead. A second start answers 409 while the backup runs.
const backupResumeHelp = "the server continues backup %s on its own and it needs no second run: " +
	"read its state with GET %s/api/dustpan/v1/backups/%s"

// backupContinuesHelp says what to do when a second start finds a backup that
// runs: the server continues it, so the operator reads its state and does not
// start again.
const backupContinuesHelp = "the server continues backup %s on its own: " +
	"read its state with GET %s/api/dustpan/v1/backups/%s"

// backupAlreadyRunningCode is the error code of a start that another backup
// refused.
const backupAlreadyRunningCode = "backup.already-running"

// runningBackupAnswer is the part of a coded error answer that names the
// running backup.
type runningBackupAnswer struct {
	ErrorCode string                `json:"errorCode"`
	ErrorArgs runningBackupArgument `json:"errorArgs"`
}

// runningBackupArgument is the argument of the code backup.already-running.
type runningBackupArgument struct {
	Backup string `json:"backup"`
}

// runningBackupID returns the ID of the running backup that a 409 answer with
// the code backup.already-running names. It answers false for any other
// answer, and for an ID that has characters outside the ID alphabet, because
// the text goes to a terminal and into a URL.
func runningBackupID(status int, raw []byte) (string, bool) {
	if status != http.StatusConflict {
		return "", false
	}

	var doc runningBackupAnswer
	if err := json.Unmarshal(raw, &doc); err != nil || doc.ErrorCode != backupAlreadyRunningCode {
		return "", false
	}

	if _, err := backup.ParseID(doc.ErrorArgs.Backup); err != nil {
		return "", false
	}

	return doc.ErrorArgs.Backup, true
}

// backupFlags holds the settings of the backup subcommand.
type backupFlags struct {
	server     string
	caFile     string
	allowTLS12 bool
}

// register registers the flags of the command. It returns the error of a
// bool variable that holds a value that is not a bool, before any request.
func (f *backupFlags) register(fs *flag.FlagSet) error {
	cli.ByFlag("server").String(fs, &f.server)
	cli.ByFlag("ca-file").String(fs, &f.caFile)
	allowTLS12Err := cli.ByFlag("allow-tls12").Bool(fs, &f.allowTLS12)

	return allowTLS12Err
}

// backupStartResponse answers a started backup: its ID.
type backupStartResponse struct {
	ID string `json:"id"`
}

// BackupManifest holds the manifest fields the command prints: the SQL size
// of the backup, and the registry release files of each namespace.
type BackupManifest struct {
	SQLSize int64 `json:"sqlSize"`
	// RegistryFiles holds one section per namespace with release files.
	RegistryFiles map[string]backup.RegistryFileSection `json:"registryFiles"`
	// LeftOutJobs names the ended jobs whose body the backup left out.
	LeftOutJobs *backup.LeftOutJobs `json:"leftOutJobs"`
}

// BackupStatusResponse answers one backup: its state and, when the backup
// succeeded, the manifest.
type BackupStatusResponse struct {
	ExpiryCount       *int64          `json:"expiryCount"`
	LivingExpiryCount *int64          `json:"livingExpiryCount"`
	ID                string          `json:"id"`
	State             string          `json:"state"`
	Error             string          `json:"error"`
	Manifest          *BackupManifest `json:"manifest"`
}

// BackupCommand runs `opendustpan backup`: it starts a backup, waits until
// it leaves running, and prints the ID, the state and the size with the
// key and plain-text warnings. A failed backup prints the same lines and
// returns an error, so the exit code is 1.
func BackupCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	var f backupFlags

	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { cli.PrintUsage(fs, cli.BackupCommand(nil).Settings) }

	if err := f.register(fs); err != nil {
		return fmt.Errorf("read settings: %w", err)
	}

	if err := cli.Parse(fs, args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	if fs.NArg() != 0 {
		return ErrUsage
	}

	server := strings.TrimSpace(f.server)
	if server == "" {
		return fmt.Errorf(
			"%w: set --server (%s) to the server base URL and run opendustpan backup again",
			ErrBackupNeedsServer,
			BackupServerEnvVar,
		)
	}

	if err := cli.CheckServer(cli.ByFlag("server").SourceIn(fs), server); err != nil {
		return err
	}

	token, err := BackupToken(ctx)
	if err != nil {
		return err
	}

	client, err := newBackupHTTPClient(f.caFile, "run opendustpan backup again", f.allowTLS12, stderr)
	if err != nil {
		return err
	}

	id, err := startBackup(ctx, client, server, token)
	if err != nil {
		return err
	}

	doc, err := waitBackup(ctx, client, server, token, id)
	if err != nil {
		return err
	}

	if err := writeBackupReport(stdout, doc); err != nil {
		return err
	}

	if doc.State != stateSucceeded {
		return fmt.Errorf(
			"%w %s: %s: "+rerunHelp,
			ErrBackupFailed,
			id,
			backupFailureText(doc),
			server,
		)
	}

	return nil
}

// BackupToken returns the access token from DUSTPAN_ADMIN_TOKEN, or from the
// file in DUSTPAN_ADMIN_TOKEN_FILE when the variable is empty: the first
// token, as the server signs each token in as a distinct administrator. No
// token is an error that names both settings and the one command that helps.
func BackupToken(ctx context.Context) (string, error) {
	return backupTokenFor(ctx, "run opendustpan backup again")
}

// backupTokenFor is BackupToken with the one command that helps given by the
// caller, so that the error of each command names that command.
func backupTokenFor(ctx context.Context, rerun string) (string, error) {
	tokens, err := LoadAdminTokensFrom(ctx, os.LookupEnv)
	if err != nil && !errors.Is(err, ErrAdminTokenMissing) {
		return "", err
	}

	for _, entry := range tokens {
		if token := strings.TrimSpace(entry); token != "" {
			return token, nil
		}
	}

	return "", fmt.Errorf(
		"%w: set %s or %s and %s",
		ErrBackupNoToken,
		AdminTokenEnvVar,
		AdminTokenFileEnvVar,
		rerun,
	)
}

// newBackupHTTPClient returns the API client of the backup and restore
// commands: the system store with the PEM bundle in caFile added when set.
// An empty caFile trusts the system store alone. rerun names the one command
// that helps, for example "run opendustpan backup again". The client prints
// one warning on stderr when the server says that the access token expires
// soon (ADR 53, decision 11).
func newBackupHTTPClient(caFile, rerun string, allowTLS12 bool, stderr io.Writer) (*http.Client, error) {
	transport, err := cli.NewClientTransport(caFile, rerun, allowTLS12, ErrBackupNoCA, ErrBackupTransport)
	if err != nil {
		return nil, fmt.Errorf("backup client: %w", err)
	}

	return warnOnExpiry(&http.Client{Timeout: backupRequestTimeout, Transport: transport}, stderr), nil
}

// backupEndpoint joins the server base URL with path, without a double
// slash.
func backupEndpoint(server, path string) string {
	return strings.TrimSuffix(server, "/") + path
}

// backupAuth sets the Bearer credential of the installation API.
func backupAuth(req *http.Request, token string) {
	req.Header.Set("Authorization", "Bearer "+token)
}

// startBackup starts a backup and answers its ID. A second start while one
// runs gives the message of the server, which names the running backup.
func startBackup(ctx context.Context, client *http.Client, server, token string) (string, error) {
	endpoint := backupEndpoint(server, "/api/dustpan/v1/backups")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, http.NoBody)
	if err != nil {
		return "", fmt.Errorf(
			"start backup: %w: check --server and "+rerunHelp,
			err,
			server,
		)
	}

	backupAuth(req, token)

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf(
			"start backup: %w: check --server and "+rerunHelp,
			err,
			server,
		)
	}

	defer func() {
		_ = resp.Body.Close() //nolint:errcheck // The body was read to completion where it matters.
	}()

	if resp.StatusCode != http.StatusAccepted {
		return "", backupStartRefusal(resp, server)
	}

	var doc backupStartResponse

	if err := decodeCappedJSON(resp.Body, MaxClientBodyBytes, &doc); err != nil || strings.TrimSpace(doc.ID) == "" {
		return "", fmt.Errorf(
			"%w: the server answered no backup ID: check the server log and "+rerunHelp,
			ErrBackupStart,
			server,
		)
	}

	return doc.ID, nil
}

// backupStartRefusal returns the error of a backup start that the server did not
// accept. A 409 with the code backup.already-running says that the server
// continues the named backup, so the operator reads its state and does not
// start again. Any other answer gives the text of the server and, for a 5xx,
// the one command that helps.
func backupStartRefusal(resp *http.Response, server string) error {
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxClientBodyBytes+1))
	if readErr != nil || len(raw) > MaxClientBodyBytes {
		// Same as decodeErrorAnswer: a failed or oversize read gives the status alone.
		raw = nil
	}

	if running, ok := runningBackupID(resp.StatusCode, raw); ok {
		return fmt.Errorf("%w: a backup is already running: "+backupContinuesHelp,
			ErrBackupStart, running, server, running)
	}

	hint := fmt.Sprintf("check the server log and "+rerunHelp, server)

	return fmt.Errorf("%w: %s", ErrBackupStart, answerText(resp.StatusCode, errorAnswerText(resp.Status, raw), hint))
}

// readBackup reads one backup row.
func readBackup(
	ctx context.Context, client *http.Client, server, token, id string,
) (BackupStatusResponse, error) {
	endpoint := backupEndpoint(server, "/api/dustpan/v1/backups/"+url.PathEscape(id))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, http.NoBody)
	if err != nil {
		return BackupStatusResponse{}, fmt.Errorf(
			"%w %s: %w: "+backupResumeHelp,
			ErrBackupRead,
			id,
			err,
			id,
			server,
			id,
		)
	}

	backupAuth(req, token)

	resp, err := client.Do(req)
	if err != nil {
		return BackupStatusResponse{}, fmt.Errorf(
			"%w %s: %w: "+backupResumeHelp,
			ErrBackupRead,
			id,
			err,
			id,
			server,
			id,
		)
	}

	defer func() {
		_ = resp.Body.Close() //nolint:errcheck // The body was read to completion below.
	}()

	if resp.StatusCode != http.StatusOK {
		hint := fmt.Sprintf(backupResumeHelp, id, server, id)

		return BackupStatusResponse{}, fmt.Errorf(
			"%w %s: %s",
			ErrBackupRead,
			id,
			answerText(resp.StatusCode, decodeErrorAnswer(resp), hint),
		)
	}

	var doc BackupStatusResponse

	if err := decodeCappedJSON(resp.Body, MaxManifestAnswerBytes, &doc); err != nil {
		return BackupStatusResponse{}, fmt.Errorf(
			"%w %s: %w: "+backupResumeHelp,
			ErrBackupRead,
			id,
			err,
			id,
			server,
			id,
		)
	}

	return doc, nil
}

// waitBackup polls one backup until it leaves running and answers its
// last row. A canceled context stops the wait with the context error.
func waitBackup(
	ctx context.Context, client *http.Client, server, token, id string,
) (BackupStatusResponse, error) {
	timer := time.NewTimer(backupPollInterval)
	defer timer.Stop()

	for {
		doc, err := readBackup(ctx, client, server, token, id)
		if err != nil {
			return BackupStatusResponse{}, err
		}

		if doc.State != "running" {
			return doc, nil
		}

		select {
		case <-ctx.Done():
			return BackupStatusResponse{}, fmt.Errorf(
				"wait for backup %s: %w: "+backupResumeHelp,
				id,
				ctx.Err(),
				id,
				server,
				id,
			)
		case <-timer.C:
			timer.Reset(backupPollInterval)
		}
	}
}

// backupFailureText answers the error text of a failed backup row, or a
// fallback when the row holds none.
func backupFailureText(doc BackupStatusResponse) string {
	if strings.TrimSpace(doc.Error) != "" {
		return strings.TrimSpace(doc.Error)
	}

	return "the server reported no error text"
}

// backupSizeText answers the SQL size of a succeeded backup row, or an
// empty string when the manifest is missing.
func backupSizeText(doc BackupStatusResponse) string {
	if doc.Manifest == nil {
		return ""
	}

	return fmt.Sprintf(" (SQL %d bytes)", doc.Manifest.SQLSize)
}

// backupRegistryFilesText answers the registry file report of a backup row:
// the count of copied registry release files and their total bytes.
func backupRegistryFilesText(doc BackupStatusResponse) string {
	if doc.Manifest == nil {
		return ""
	}

	report := backup.RegistryFileReportOf(doc.Manifest.RegistryFiles)

	return fmt.Sprintf("registry files: %d files, %d bytes", report.Count, report.TotalBytes)
}

// leftOutHead starts each line that names jobs whose record a backup left out.
const leftOutHead = "warning: the backup left out the unreadable record of ended jobs: "

// writeLeftOutJobs prints one line for each group of ended jobs whose record
// the backup left out. The backup restores, and the job history keeps the ID,
// the unit, the state and the times of each job.
func writeLeftOutJobs(stdout io.Writer, left *backup.LeftOutJobs) error {
	if left == nil {
		return nil
	}

	for _, line := range left.Texts(leftOutHead) {
		if _, err := fmt.Fprintln(stdout, line); err != nil {
			return fmt.Errorf("write output: %w", err)
		}
	}

	return nil
}

// backupExpiryLine leaves output unchanged for a server that omits a count.
func backupExpiryLine(count, living *int64) string {
	line := ""
	if count != nil {
		line = fmt.Sprintf("claim expiries: %d\n", *count)
	}

	if living != nil {
		line += fmt.Sprintf("claim expiries with a live process since the last recorded step: %d\n", *living)
	}

	return line
}

// writeBackupReport prints the ID, the state, the SQL size and the registry
// file report of the backup. It then prints that a backup cannot
// decrypt secrets without the key-encryption key and that a backup holds
// sealed OpenTofu state, so the operator protects the target and keeps the
// key apart from it (ADR 41 decision 10).
func writeBackupReport(stdout io.Writer, doc BackupStatusResponse) error {
	line := backupExpiryLine(doc.ExpiryCount, doc.LivingExpiryCount)
	if _, err := fmt.Fprintf(stdout, "backup %s %s%s\n%s", doc.ID, doc.State, backupSizeText(doc), line); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	if line := backupRegistryFilesText(doc); line != "" {
		if _, err := fmt.Fprintln(stdout, line); err != nil {
			return fmt.Errorf("write output: %w", err)
		}
	}

	warnings := []string{
		"A backup cannot decrypt secrets without " + KeyEnvVar + ".",
		"A backup holds OpenTofu state that the server encrypted: protect the target.",
	}

	for _, line := range warnings {
		if _, err := fmt.Fprintln(stdout, line); err != nil {
			return fmt.Errorf("write output: %w", err)
		}
	}

	if doc.Manifest == nil {
		return nil
	}

	return writeLeftOutJobs(stdout, doc.Manifest.LeftOutJobs)
}
