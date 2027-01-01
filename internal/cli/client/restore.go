package client

// Restore subcommand of the installation API (ADR 38, ADR 39): a client of
// POST /api/dustpan/v1/restores and GET /api/dustpan/v1/restores/{id} (ADR 17).
//
//	opendustpan restore --server https://dustpan.example --backup bkp-aaa [--check-only] [--force] [--ca-file ca.pem]
//
// The command starts a restore, waits until it leaves checking and applying,
// and prints the ID, the state and the backup taken before it. A check-only
// restore runs the same checks and applies nothing. With --force the server
// cancels active updates and runs first. The access token comes from
// DUSTPAN_ADMIN_TOKEN or from the file in DUSTPAN_ADMIN_TOKEN_FILE, never
// from a flag. When the setting holds several tokens, the command uses the
// first one. A TLS server is trusted through the system store with an
// optional --ca-file bundle. The exit code is 0 on a succeeded restore and 1
// on a failed restore or an error. The server reads its own configured
// backup target and its own live stores: the command takes no --from,
// --database, --blob-dir or --blob-store.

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
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/backup"
)

// Sentinel errors of the restore subcommand. Each error text names what
// failed and the one command that helps.
var (
	// ErrRestoreNeedsServer reports a restore run without --server.
	ErrRestoreNeedsServer = errors.New("restore needs --server")
	// ErrRestoreNeedsBackup reports a restore run without --backup.
	ErrRestoreNeedsBackup = errors.New("restore needs --backup")
	// ErrRestoreFailed reports a restore that left checking and applying
	// without success.
	ErrRestoreFailed = errors.New("restore failed")
	// ErrRestoreStart reports a restore that never started.
	ErrRestoreStart = errors.New("start restore failed")
	// ErrRestoreRead reports a restore row that never arrived.
	ErrRestoreRead = errors.New("read restore failed")
	// ErrRestoreMissing reports a restore row the server does not hold.
	// waitRestore uses it to tell a transient swap gap from other read
	// failures: after one successful read, a missing row retries.
	ErrRestoreMissing = errors.New("restore not found")
)

// restoreRerunHelp names the one command that helps after a restore error:
// the same restore command against the same server.
const restoreRerunHelp = "run opendustpan restore --server %s --backup %s again"

// restoreActiveJobText is in the error text of such a restore when a job that
// changes resources is a part of the active work.
const restoreActiveJobText = "wait until each job ends"

// restoreForceHelp names the two ways past active work: end the work, or
// run the same restore with --force, which cancels it.
const restoreForceHelp = "end that work, or run opendustpan restore --server %s --backup %s --force to cancel it"

// restoreJobsHelp names the ways past a job that changes resources. It does
// not offer --force first: force does not stop the job, which can then lose its
// result and its state.
const restoreJobsHelp = "wait until each job ends, or cancel it, then run opendustpan restore --server %s --backup %s " +
	"again. Use --force only when you accept that a job can lose its result and its state"

// restoreCorruptHelp names the one command that helps after a restore of a
// backup with corrupt data: the check of the backup, which names each missing
// or bad object. A second run of the same restore fails in the same way.
const restoreCorruptHelp = "run opendustpan backup check --server %s --backup %s to find each missing, bad or " +
	"damaged object, or restore another backup"

// restoreDamagedJobHelp names the one action that helps after a restore of a
// backup with a damaged job row. The server of the backup holds the row, so a
// restore of the same backup fails again. The cancel route of the job ends the
// row, and a new backup then holds no damaged row.
const restoreDamagedJobHelp = "cancel the damaged job on the server that made the backup " +
	"(POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/cancel), run opendustpan backup there, " +
	"and restore the new backup, or restore another backup"

// restoreResumeHelp says what to do when the command cannot read a restore
// that started: the server resumes the restore on its own, for example after
// the database comes back, so a second run is not needed. The operator reads
// the state of the restore instead.
const restoreResumeHelp = "the server resumes restore %s on its own and it needs no second run: " +
	"read its state with GET %s/api/dustpan/v1/restores/%s"

// restoreDamagedHelp names the one command that helps after a restore that
// stopped at live blobs whose bytes do not match their records or do not
// open: the server text names the keys, and the operator puts their good
// bytes back first. To copy them has no bound. To move the wrong files away
// has the bound on missing live blobs.
const restoreDamagedHelp = "keep each wrong file under another name, then put the good bytes back at the keys " +
	"above: copy them from blobs/<key> in the backup target when the backup holds the file, " +
	"or from another copy of the blob store, then " +
	restoreRerunHelp

// restoreMissingHelp names the one command that helps after a restore that
// stopped at more missing live blobs than its bound allows.
const restoreMissingHelp = "run opendustpan store check --server %s --target blobs to check the blob store " +
	"setting of the server, then " + restoreRerunHelp

// restorePreBackupHelp names the one command that helps after a restore that
// stopped at its backup of the live data: a backup alone shows if the cause is
// gone, and it changes no live data.
const restorePreBackupHelp = "run opendustpan backup --server %s until it succeeds, then " + restoreRerunHelp

// restoreBreakGlassHelp names the one action that helps after a restore that
// stopped because the restored data would hold fewer working break-glass
// accounts than the live data, and fewer than 2.
const restoreBreakGlassHelp = "restore a backup that holds at least 2 working break-glass accounts"

// restoreBreakGlassPasswordHelp names the one action that helps after a
// restore that stopped because the restored data holds a break-glass account
// with a local password.
const restoreBreakGlassPasswordHelp = "restore a backup that holds no break-glass account with a local password"

// restoreUncheckedHelp names the code of a restore whose live data did not pass
// its checks, and the command that helps: the restore of another backup. The
// error text of the server names the other way out.
const restoreUncheckedHelp = "%s: run opendustpan restore --server %s with --backup and the ID of another backup"

// restoreDataNotCheckedHelp names the action that helps after a restore that
// stopped after its swap, before the end of the check of the restored data.
const restoreDataNotCheckedHelp = "the restored data is live; run opendustpan backup and opendustpan backup check " +
	"to check it, or restore the backup before restore"

// restoreDataLiveHelp names the action that helps after a restore that stopped
// after the check of the restored data. A new restore would replace the live
// data again and give nothing more.
const restoreDataLiveHelp = "do not run the restore again; the next restore of another backup drops the staging " +
	"data that stays"

// restoreFlags holds the settings of the restore subcommand.
type restoreFlags struct {
	server     string
	caFile     string
	allowTLS12 bool
	backup     string
	checkOnly  bool
	force      bool
}

// register registers the flags of the command. It returns the error of a
// bool variable that holds a value that is not a bool, before any request.
func (f *restoreFlags) register(fs *flag.FlagSet) error {
	cli.ByFlag("server").String(fs, &f.server)
	cli.ByFlag("ca-file").String(fs, &f.caFile)
	allowTLS12Err := cli.ByFlag("allow-tls12").Bool(fs, &f.allowTLS12)
	cli.ByFlag("backup").String(fs, &f.backup)
	checkOnlyErr := cli.ByFlag("check-only").Bool(fs, &f.checkOnly)
	forceErr := cli.ByFlag("force").Bool(fs, &f.force)

	return errors.Join(allowTLS12Err, checkOnlyErr, forceErr)
}

// RestoreStartRequest asks the server for one restore: the backup ID from
// its configured target, whether to check only, and whether to cancel active
// work first.
type RestoreStartRequest struct {
	BackupID  string `json:"backupID"`
	CheckOnly bool   `json:"checkOnly,omitempty"`
	Force     bool   `json:"force,omitempty"`
}

// restoreStartResponse answers a started restore: its ID. The backup taken
// before the apply appears in the polled status row, not here.
type restoreStartResponse struct {
	ID       string           `json:"id"`
	Warnings []RestoreWarning `json:"warnings"`
}

// RestoreWarning is a warning of a restore: a stable code and the text for
// the operator. The restore goes on after a warning.
type RestoreWarning struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// RestoreDevData states the dev data of a restore: the removal of a restore
// that ran, or, for a check-only restore, the removal that it would make.
type RestoreDevData struct {
	Principals int64            `json:"principals"`
	Classes    map[string]int64 `json:"classes"`
}

// RestoredJobs counts what a restore did with the jobs of the backup that had
// not ended.
type RestoredJobs struct {
	Canceled         int64 `json:"canceled"`
	Failed           int64 `json:"failed"`
	LockedWorkspaces int64 `json:"lockedWorkspaces"`
}

// EndedNotifications counts the notifications that waited at the time of the
// backup and that a restore ended.
type EndedNotifications struct {
	WaitingDeliveries     int64 `json:"waitingDeliveries"`
	UnroutedNotifications int64 `json:"unroutedNotifications"`
}

// RestoredRunners counts what a restore did with the runners and the join
// tokens of the backup.
type RestoredRunners struct {
	RetiredRunners  int64 `json:"retiredRunners"`
	KeptRunnerKeys  int64 `json:"keptRunnerKeys"`
	DrainingRunners int64 `json:"drainingRunners"`
	EndedJoinTokens int64 `json:"endedJoinTokens"`
	ActiveRunners   int64 `json:"activeRunners"`
	OpenJoinTokens  int64 `json:"openJoinTokens"`
}

// RestoredShreds counts what a restore purged and redacted again.
type RestoredShreds struct {
	PurgedUnits    int64 `json:"purgedUnits"`
	RedactedItems  int64 `json:"redactedItems"`
	StoppedRecords int64 `json:"stoppedRecords"`
}

// RestoredIssuerKeys counts what a restore did with the signing keys of the
// OIDC issuer of the namespaces.
type RestoredIssuerKeys struct {
	EndedKeys        int64 `json:"endedKeys"`
	KeptKeys         int64 `json:"keptKeys"`
	NewKeyNamespaces int64 `json:"newKeyNamespaces"`
	ActiveKeys       int64 `json:"activeKeys"`
}

// RestoreManifest holds the manifest fields the command prints: the SQL
// size of the restored backup.
type RestoreManifest struct {
	SQLSize int64 `json:"sqlSize"`
}

// RestoreStatusResponse answers one restore: its state and, when the restore
// succeeded, the manifest.
type RestoreStatusResponse struct {
	ID          string           `json:"id"`
	State       string           `json:"state"`
	BackupID    string           `json:"backupID"`
	PreBackupID string           `json:"preBackupID"`
	Error       string           `json:"error"`
	ErrorCode   string           `json:"errorCode"`
	Manifest    *RestoreManifest `json:"manifest"`
	Warnings    []RestoreWarning `json:"warnings"`
	DevData     *RestoreDevData  `json:"devData"`
	Jobs        *RestoredJobs    `json:"jobs"`
	// LeftOutJobs names the ended jobs whose body the restored backup left out.
	LeftOutJobs   *backup.LeftOutJobs `json:"leftOutJobs"`
	Runners       *RestoredRunners    `json:"runners"`
	Shreds        *RestoredShreds     `json:"shreds"`
	IssuerKeys    *RestoredIssuerKeys `json:"issuerKeys"`
	HeldUnits     []string            `json:"heldUnits"`
	MoreHeldUnits bool                `json:"moreHeldUnits"`
	// PreBackupFound is what the backup before the restore found at the live
	// files, and NotHeld is what the restored backup holds no copy of.
	PreBackupFound *LiveFindings       `json:"preBackupFound"`
	NotHeld        *LiveFindings       `json:"notHeld"`
	Notifications  *EndedNotifications `json:"notifications"`
	Retractions    *RetractionChanges  `json:"retractions"`
}

// devBackupKind is the value of installationKind in the manifest of a backup
// of a dev installation.
const devBackupKind = "dev"

// stateSucceeded is the state of a backup or a restore row that ended well.
const stateSucceeded = "succeeded"

// devBackupNotice is what the command prints before it starts a restore of a
// backup of a dev installation. The server decides: it refuses the restore
// unless it started with the setting that allows it.
const devBackupNotice = "warning: this backup is from a dev installation. " +
	"A production installation refuses it unless the server started with " +
	"`--unsafe-allow-restoring-dev-installation-backups-into-production`. " +
	"A restore that the server allows removes the dev users and their data. We do not recommend this restore."

// RestoreCommand runs `opendustpan restore`: it starts a restore, waits until
// it leaves checking and applying, and prints the ID, the state and the
// backup taken before it. A failed restore prints the same lines and returns
// an error, so the exit code is 1.
func RestoreCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	run, err := parseRestoreArgs(args, stderr)
	if err != nil {
		return err
	}

	server := run.server
	id := run.backupID
	f := run.flags

	token, err := restoreToken(ctx, server, id)
	if err != nil {
		return err
	}

	client, err := newBackupHTTPClient(f.caFile, fmt.Sprintf(restoreRerunHelp, server, id), f.allowTLS12, stderr)
	if err != nil {
		return err
	}

	// Read the manifest first, so the warning comes before the restore
	// starts. A backup that cannot be read here gets its own error from the
	// restore, so this read never stops the command.
	kindRead := restoreReadParams{client: client, server: server, token: token, restoreID: "", backupID: id}
	warnDevBackup(ctx, kindRead, stderr)

	started, err := startRestore(ctx, startRestoreParams{
		client:    client,
		server:    server,
		token:     token,
		backupID:  id,
		checkOnly: f.checkOnly,
		force:     f.force,
	})
	if err != nil {
		return err
	}

	doc, err := waitRestore(ctx, restoreReadParams{
		client:    client,
		server:    server,
		token:     token,
		restoreID: started.ID,
		backupID:  id,
	})
	if err != nil {
		return err
	}

	if err := writeRestoreReport(stdout, doc, restoreReportOptions{checkOnly: f.checkOnly}); err != nil {
		return err
	}

	if err := writeRestoreWarnings(stdout, started.Warnings, doc); err != nil {
		return err
	}

	if doc.State != stateSucceeded {
		return fmt.Errorf("%w %s: %s", ErrRestoreFailed, started.ID, restoreFailureLine(doc, f, server, id))
	}

	return nil
}

// restoreRun carries one parsed restore invocation: the flags, the server,
// and the backup ID.
type restoreRun struct {
	flags    restoreFlags
	server   string
	backupID string
}

// parseRestoreArgs parses the restore flags and returns the server, the
// backup ID, and the flags. It fails on unknown flags, positional arguments,
// and a missing --server or --backup.
func parseRestoreArgs(args []string, stderr io.Writer) (restoreRun, error) {
	var f restoreFlags

	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { cli.PrintUsage(fs, cli.RestoreCommand(nil).Settings) }

	if err := f.register(fs); err != nil {
		return restoreRun{}, fmt.Errorf("read settings: %w", err)
	}

	if err := cli.Parse(fs, args); err != nil {
		return restoreRun{}, fmt.Errorf("parse flags: %w", err)
	}

	if fs.NArg() != 0 {
		return restoreRun{}, ErrUsage
	}

	server := strings.TrimSpace(f.server)
	if server == "" {
		return restoreRun{}, fmt.Errorf(
			"%w: set --server (%s) to the server base URL and run opendustpan restore again",
			ErrRestoreNeedsServer,
			BackupServerEnvVar,
		)
	}

	if err := cli.CheckServer(cli.ByFlag("server").SourceIn(fs), server); err != nil {
		return restoreRun{}, err
	}

	id := strings.TrimSpace(f.backup)
	if id == "" {
		return restoreRun{}, fmt.Errorf(
			"%w: set --backup to the backup ID and run opendustpan restore --server %s again",
			ErrRestoreNeedsBackup,
			server,
		)
	}

	if _, err := backup.ParseID(id); err != nil {
		return restoreRun{}, cli.ByFlag("backup").Refuse(cli.SourceFlag, errBackupIDForm, err)
	}

	return restoreRun{flags: f, server: server, backupID: id}, nil
}

// restoreToken returns the access token from DUSTPAN_ADMIN_TOKEN, or from
// the file in DUSTPAN_ADMIN_TOKEN_FILE when the variable is empty: the first
// token, as the server signs each token in as a distinct administrator. No
// token is an error that names both settings and the one command that helps.
func restoreToken(ctx context.Context, server, id string) (string, error) {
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
		"%w: set %s or %s and "+restoreRerunHelp,
		ErrBackupNoToken,
		AdminTokenEnvVar,
		AdminTokenFileEnvVar,
		server,
		id,
	)
}

// startRestoreParams carries one restore start: the client, the server, the
// token, the backup ID, and the check-only and force flags.
type startRestoreParams struct {
	client    *http.Client
	server    string
	token     string
	backupID  string
	checkOnly bool
	force     bool
}

// startRestore starts a restore and answers its ID. A second start while one
// runs gives the message of the server, which names the running restore.
func startRestore(ctx context.Context, params startRestoreParams) (restoreStartResponse, error) {
	server := params.server
	id := params.backupID

	endpoint := backupEndpoint(server, "/api/dustpan/v1/restores")

	data, err := json.Marshal(RestoreStartRequest{
		BackupID:  params.backupID,
		CheckOnly: params.checkOnly,
		Force:     params.force,
	})
	if err != nil {
		return restoreStartResponse{}, fmt.Errorf(
			"start restore: %w: check --backup and "+restoreRerunHelp,
			err,
			server,
			id,
		)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(data)))
	if err != nil {
		return restoreStartResponse{}, fmt.Errorf(
			"start restore: %w: check --server and "+restoreRerunHelp,
			err,
			server,
			id,
		)
	}

	req.Header.Set("Content-Type", "application/json")

	backupAuth(req, params.token)

	resp, err := params.client.Do(req)
	if err != nil {
		return restoreStartResponse{}, fmt.Errorf(
			"start restore: %w: check --server and "+restoreRerunHelp,
			err,
			server,
			id,
		)
	}

	defer func() {
		_ = resp.Body.Close() //nolint:errcheck // The body was read to completion where it matters.
	}()

	if resp.StatusCode != http.StatusAccepted {
		hint := fmt.Sprintf("check the server log and "+restoreRerunHelp, server, id)

		return restoreStartResponse{}, fmt.Errorf(
			"%w: %s",
			ErrRestoreStart,
			answerText(resp.StatusCode, decodeErrorAnswer(resp), hint),
		)
	}

	return readRestoreStart(resp.Body, server, id)
}

// readRestoreStart reads the answer of a started restore: the restore ID.
func readRestoreStart(body io.Reader, server, id string) (restoreStartResponse, error) {
	var doc restoreStartResponse

	if err := decodeCappedJSON(body, MaxClientBodyBytes, &doc); err != nil {
		return restoreStartResponse{}, fmt.Errorf(
			"%w: %w: check the server log and "+restoreRerunHelp,
			ErrRestoreStart,
			err,
			server,
			id,
		)
	}

	if strings.TrimSpace(doc.ID) == "" {
		return restoreStartResponse{}, fmt.Errorf(
			"%w: the server answered no restore ID: check the server log and "+restoreRerunHelp,
			ErrRestoreStart,
			server,
			id,
		)
	}

	return doc, nil
}

// restoreReadParams carries one restore read: the client, the server, the
// token, the polled restore ID, and the requested backup ID. The hint names
// the backup, so an operator who follows the error reruns a command that can
// work; the restore ID stays only in the failure prefix.
type restoreReadParams struct {
	client    *http.Client
	server    string
	token     string
	restoreID string
	backupID  string
}

// readRestore reads one restore row.
func readRestore(ctx context.Context, params restoreReadParams) (RestoreStatusResponse, error) {
	endpoint := backupEndpoint(params.server, "/api/dustpan/v1/restores/"+url.PathEscape(params.restoreID))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, http.NoBody)
	if err != nil {
		return RestoreStatusResponse{}, fmt.Errorf(
			"%w %s: %w: "+restoreResumeHelp,
			ErrRestoreRead,
			params.restoreID,
			err,
			params.restoreID,
			params.server,
			params.restoreID,
		)
	}

	backupAuth(req, params.token)

	resp, err := params.client.Do(req)
	if err != nil {
		return RestoreStatusResponse{}, fmt.Errorf(
			"%w %s: %w: "+restoreResumeHelp,
			ErrRestoreRead,
			params.restoreID,
			err,
			params.restoreID,
			params.server,
			params.restoreID,
		)
	}

	defer func() {
		_ = resp.Body.Close() //nolint:errcheck // The body was read to completion below.
	}()

	if resp.StatusCode != http.StatusOK {
		return RestoreStatusResponse{}, restoreStatusError(resp, params)
	}

	var doc RestoreStatusResponse

	if err := decodeCappedJSON(resp.Body, MaxManifestAnswerBytes, &doc); err != nil {
		return RestoreStatusResponse{}, fmt.Errorf(
			"%w %s: %w: "+restoreResumeHelp,
			ErrRestoreRead,
			params.restoreID,
			err,
			params.restoreID,
			params.server,
			params.restoreID,
		)
	}

	return doc, nil
}

// restoreStatusError answers the read error for a non-200 status. A missing
// row wraps ErrRestoreMissing so the wait tells a transient swap gap from
// other failures; any other status is a plain read failure.
func restoreStatusError(resp *http.Response, params restoreReadParams) error {
	hint := fmt.Sprintf(restoreResumeHelp, params.restoreID, params.server, params.restoreID)
	text := answerText(resp.StatusCode, decodeErrorAnswer(resp), hint)

	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w %s: %w: %s", ErrRestoreRead, params.restoreID, ErrRestoreMissing, text)
	}

	return fmt.Errorf("%w %s: %s", ErrRestoreRead, params.restoreID, text)
}

// waitRestore polls one restore until it leaves checking and applying and
// answers its last row. A missing row after one successful read waits one
// poll interval and retries until the context ends: the swap hides the row
// between the apply and its recreate. A missing row before any successful
// read fails at once, so a wrong ID never polls forever. A canceled context
// stops the wait with the context error.
func waitRestore(ctx context.Context, params restoreReadParams) (RestoreStatusResponse, error) {
	timer := time.NewTimer(backupPollInterval)
	defer timer.Stop()

	sawRow := false

	for {
		doc, err := readRestore(ctx, params)
		if err != nil {
			if !sawRow || !errors.Is(err, ErrRestoreMissing) {
				return RestoreStatusResponse{}, err
			}

			if waitErr := waitRestoreMissing(ctx, timer, params); waitErr != nil {
				return RestoreStatusResponse{}, waitErr
			}

			continue
		}

		sawRow = true

		if doc.State != "checking" && doc.State != "applying" {
			return doc, nil
		}

		select {
		case <-ctx.Done():
			return RestoreStatusResponse{}, fmt.Errorf(
				"wait for restore %s: %w: "+restoreResumeHelp,
				params.restoreID,
				ctx.Err(),
				params.restoreID,
				params.server,
				params.restoreID,
			)
		case <-timer.C:
			timer.Reset(backupPollInterval)
		}
	}
}

// waitRestoreMissing waits one poll interval after a transient missing row.
// A canceled context stops the wait with the context error.
func waitRestoreMissing(ctx context.Context, timer *time.Timer, params restoreReadParams) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf(
			"wait for restore %s: %w: "+restoreResumeHelp,
			params.restoreID,
			ctx.Err(),
			params.restoreID,
			params.server,
			params.restoreID,
		)
	case <-timer.C:
		timer.Reset(backupPollInterval)

		return nil
	}
}

// restoreFailureLine answers the error text of a failed restore and the one
// command that helps. The text of a restore that failed after its swap ends
// with its command already, so the line adds only the server address to it.
func restoreFailureLine(doc RestoreStatusResponse, f restoreFlags, server, id string) string {
	text := restoreFailureText(doc)

	for _, known := range []string{backup.AfterSwapText, backup.UnknownSwapText} {
		if !strings.Contains(text, known) {
			continue
		}

		if step, args, found := strings.Cut(text, backup.AfterSwapCommand); found {
			return step + "run opendustpan restore --server " + server + " --backup " + args
		}
	}

	return strings.TrimSuffix(text, ".") + ": " + restoreFailureHelp(doc, f, server, id)
}

// restoreFailureText answers the error text of a failed restore row, or a
// fallback when the row holds none.
func restoreFailureText(doc RestoreStatusResponse) string {
	if strings.TrimSpace(doc.Error) != "" {
		return strings.TrimSpace(doc.Error)
	}

	return "the server reported no error text"
}

// restoreFailureHelp answers the one command that helps after a failed
// restore. A restore without --force that active work stopped gets the
// --force command, or the help for a job when a job is active. A restore that
// damaged or missing live blobs stopped gets the repair or the check of the
// blob store first. A restore of a backup with
// corrupt data gets the backup check command. A restore that would leave too
// few working break-glass accounts, or with a break-glass account that has a
// local password, gets the request to restore another backup. A failure of
// the backup before a restore calls for a successful backup before a retry.
// Other failures can give the same restore command again.
func restoreFailureHelp(doc RestoreStatusResponse, f restoreFlags, server, id string) string {
	// The code of the refusal chooses the help, not the text: the text
	// holds keys that the code does not depend on.
	switch backup.RestoreErrorCode(doc.ErrorCode) {
	case backup.CodeActiveWork:
		return restoreActiveWorkHelp(doc, f, server, id)
	case backup.CodeLiveBlobsDamaged:
		return fmt.Sprintf(restoreDamagedHelp, server, id)
	case backup.CodeLiveBlobsMissing:
		return fmt.Sprintf(restoreMissingHelp, server, server, id)
	case backup.CodeBlobsNotBacked:
		return fmt.Sprintf(restoreCorruptHelp, server, id)
	case backup.CodePreBackupFailed:
		return fmt.Sprintf(restorePreBackupHelp, server, server, id)
	case backup.CodePreBackupForeign, backup.CodeStuckStep:
		return fmt.Sprintf(restoreRerunHelp, server, id)
	case backup.CodeDataUnchecked:
		return fmt.Sprintf(restoreUncheckedHelp, doc.ErrorCode, server)
	case backup.CodeNoWorkingBreakGlass, backup.CodeBreakGlassPassword, backup.CodeDataNotChecked,
		backup.CodeDataLive:
		return restoreFixedHelp(backup.RestoreErrorCode(doc.ErrorCode))
	}

	return restoreTextHelp(doc, server, id)
}

// restoreTextHelp answers the command that helps after a failed restore whose
// error code names no help. The error text chooses it.
func restoreTextHelp(doc RestoreStatusResponse, server, id string) string {
	if strings.HasPrefix(strings.TrimSpace(doc.Error), backup.DamagedJobPrefix) {
		return restoreDamagedJobHelp
	}

	if strings.HasSuffix(strings.TrimSpace(doc.Error), backup.ErrCorrupt.Error()) ||
		strings.HasSuffix(strings.TrimSpace(doc.Error), backup.LiveBlobDiffersText) {
		return fmt.Sprintf(restoreCorruptHelp, server, id)
	}

	return fmt.Sprintf(restoreRerunHelp, server, id)
}

// restoreFixedHelp answers the help of a code whose help does not depend on the
// restore.
func restoreFixedHelp(code backup.RestoreErrorCode) string {
	return map[backup.RestoreErrorCode]string{
		backup.CodeNoWorkingBreakGlass: restoreBreakGlassHelp,
		backup.CodeBreakGlassPassword:  restoreBreakGlassPasswordHelp,
		backup.CodeDataNotChecked:      restoreDataNotCheckedHelp,
		backup.CodeDataLive:            restoreDataLiveHelp,
	}[code]
}

// restoreActiveWorkHelp answers the help for a restore that active work
// stopped. A restore with --force stops only when work keeps starting, so its
// help is the same command again.
func restoreActiveWorkHelp(doc RestoreStatusResponse, f restoreFlags, server, id string) string {
	switch {
	case f.force:
		return fmt.Sprintf(restoreRerunHelp, server, id)
	case strings.Contains(doc.Error, restoreActiveJobText):
		return fmt.Sprintf(restoreJobsHelp, server, id)
	default:
		return fmt.Sprintf(restoreForceHelp, server, id)
	}
}

// restoreReportOptions selects the lines of a restore report.
type restoreReportOptions struct {
	checkOnly bool
}

// writeEndedNotifications prints what the restore ended that waited in the backup.
func writeEndedNotifications(stdout io.Writer, n *EndedNotifications) error {
	if n == nil {
		return nil
	}

	text := fmt.Sprintf(
		"not sent again: %d deliveries and %d notifications with no delivery that waited in the backup\n",
		n.WaitingDeliveries, n.UnroutedNotifications,
	)

	if _, err := io.WriteString(stdout, text); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}

// writeRestoreReport prints the ID, the state, the backup taken before it
// and, when the manifest is present, the SQL size. A check-only restore that
// succeeded (a failed one ends with its error line, not with this line)
// prints that it changed nothing, so the operator knows the live data is
// untouched.
func writeRestoreReport(stdout io.Writer, doc RestoreStatusResponse, opts restoreReportOptions) error {
	size := ""
	if doc.Manifest != nil {
		size = fmt.Sprintf(" (SQL %d bytes)", doc.Manifest.SQLSize)
	}

	if _, err := fmt.Fprintf(stdout, "restore %s %s%s\n", doc.ID, doc.State, size); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	if strings.TrimSpace(doc.PreBackupID) != "" {
		if _, err := fmt.Fprintf(stdout, "backup before restore: %s\n", doc.PreBackupID); err != nil {
			return fmt.Errorf("write output: %w", err)
		}
	}

	if opts.checkOnly && doc.State == stateSucceeded {
		if _, err := fmt.Fprintln(stdout, "check only: no data changed"); err != nil {
			return fmt.Errorf("write output: %w", err)
		}
	}

	return writeRestoreChanges(stdout, &doc)
}

// writeRestoreChanges prints what changed in the swap.
func writeRestoreChanges(stdout io.Writer, doc *RestoreStatusResponse) error {
	if err := writeRestoredShreds(stdout, doc.Shreds); err != nil {
		return err
	}

	if err := writeRestoredIssuerKeys(stdout, doc.IssuerKeys); err != nil {
		return err
	}

	if err := writeEndedNotifications(stdout, doc.Notifications); err != nil {
		return err
	}

	if err := writeRetractions(stdout, doc.Retractions); err != nil {
		return err
	}

	if err := writeHeldUnits(stdout, *doc); err != nil {
		return err
	}

	return writeRestoredRunners(stdout, doc.Runners)
}

// writeRestoredShreds prints what the restore purged and redacted again, and
// the records of the backup that it stopped. It prints nothing for a restore
// that did none of these.
func writeRestoredShreds(stdout io.Writer, shreds *RestoredShreds) error {
	if shreds == nil {
		return nil
	}

	text := ""

	if shreds.PurgedUnits > 0 || shreds.RedactedItems > 0 {
		text = fmt.Sprintf("removed again after the restore: %d stacks and workspaces (purged), "+
			"%d file sets, plans and log versions (redacted)\n", shreds.PurgedUnits, shreds.RedactedItems)
	}

	if shreds.StoppedRecords > 0 {
		text += fmt.Sprintf("records of a purge or a redaction that have no effect: %d\n"+
			"The server removes nothing for them. Look for restore:stop-shred in the audit log.\n", shreds.StoppedRecords)
	}

	if _, err := io.WriteString(stdout, text); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}

// writeRestoredIssuerKeys prints what the restore did with the signing keys of
// the OIDC issuer, and the next step. It prints nothing for a restore that did
// nothing with them.
func writeRestoredIssuerKeys(stdout io.Writer, keys *RestoredIssuerKeys) error {
	if keys == nil {
		return nil
	}

	text := ""

	if keys.EndedKeys > 0 || keys.KeptKeys > 0 {
		text = fmt.Sprintf("signing keys of the OIDC issuer: %d of the backup ended, %d from before the restore stay\n",
			keys.EndedKeys, keys.KeptKeys)
	}

	if keys.NewKeyNamespaces > 0 {
		text += fmt.Sprintf("namespaces with no signing key: %d\n"+
			"Each gets new keys. Each cloud that trusts one of them must read the new key set.\n", keys.NewKeyNamespaces)
	}

	if keys.ActiveKeys > 0 {
		text += fmt.Sprintf("signing keys that sign again from the backup: %d\n"+
			"Make an emergency rotation in each namespace where a key ended after the backup.\n", keys.ActiveKeys)
	}

	if _, err := io.WriteString(stdout, text); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}

// writeHeldUnits prints only stable IDs, never arbitrary text from a server.
func writeHeldUnits(stdout io.Writer, doc RestoreStatusResponse) error {
	ids, more := doc.HeldUnits, doc.MoreHeldUnits

	if !changehold.KnownUnitIDs(ids, backup.MaxHeldUnits) || (more && len(ids) != backup.MaxHeldUnits) {
		return fmt.Errorf("%w: invalid list of held units", ErrRestoreRead)
	}

	if len(ids) == 0 {
		return nil
	}

	text := "units with an open change hold: " + strings.Join(ids, ", ")
	if more {
		text += " (more held units omitted)"
	}

	if _, err := fmt.Fprintln(stdout, text); err != nil {
		return fmt.Errorf("write held units: %w", err)
	}

	return nil
}

// writeRestoredRunners prints what the restore did with the runners and the
// join tokens of the backup, and the next step. It prints nothing for a
// restore that did nothing with them.
func writeRestoredRunners(stdout io.Writer, runners *RestoredRunners) error {
	if runners == nil {
		return nil
	}

	text := fmt.Sprintf(
		"not brought back from the backup: %d runners (retired), %d runner keys (the key from before stays), "+
			"%d runners (still drained), %d join tokens (used or revoked)\n",
		runners.RetiredRunners, runners.KeptRunnerKeys, runners.DrainingRunners, runners.EndedJoinTokens,
	)

	if runners.ActiveRunners > 0 || runners.OpenJoinTokens > 0 {
		text = fmt.Sprintf(
			"active again from the backup: %d runners, %d open join tokens\n"+
				"Retire the runners and revoke the join tokens that ended after the backup now.\n",
			runners.ActiveRunners, runners.OpenJoinTokens,
		)
	}

	if _, err := io.WriteString(stdout, text); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}

// backupKindResponse holds the one field that the notice reads from the
// answer of GET /api/dustpan/v1/backups/{id}.
type backupKindResponse struct {
	Manifest *backupKindManifest `json:"manifest"`
}

// backupKindManifest holds the kind of the manifest of a backup.
type backupKindManifest struct {
	InstallationKind string `json:"installationKind"`
}

// warnDevBackup prints the notice about a dev backup when the manifest of the
// backup says dev. A failed read prints nothing: the restore reports it.
func warnDevBackup(ctx context.Context, params restoreReadParams, stderr io.Writer) {
	endpoint := backupEndpoint(params.server, "/api/dustpan/v1/backups/"+url.PathEscape(params.backupID))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, http.NoBody)
	if err != nil {
		return
	}

	backupAuth(req, params.token)

	resp, err := params.client.Do(req)
	if err != nil {
		return
	}

	defer func() {
		_ = resp.Body.Close() //nolint:errcheck // The body was read to completion below.
	}()

	if resp.StatusCode != http.StatusOK {
		return
	}

	var doc backupKindResponse
	if err := decodeCappedJSON(resp.Body, MaxManifestAnswerBytes, &doc); err != nil {
		return
	}

	if doc.Manifest != nil && doc.Manifest.InstallationKind == devBackupKind {
		_, _ = fmt.Fprintln(stderr, devBackupNotice) //nolint:errcheck // A failed notice never stops the restore.
	}
}

// writeRestoredJobs prints what the restore did with the jobs of the backup,
// and the next step. It prints nothing for a restore that did nothing with
// them.
func writeRestoredJobs(stdout io.Writer, jobs *RestoredJobs) error {
	if jobs == nil {
		return nil
	}

	text := fmt.Sprintf("jobs that the restore ended: %d as canceled, %d as failed\n",
		jobs.Canceled, jobs.Failed)

	if jobs.LockedWorkspaces > 0 {
		text += fmt.Sprintf("workspaces locked by a restore: %d. Examine the resources of each one, "+
			"then force-unlock it.\n", jobs.LockedWorkspaces)
	}

	if _, err := io.WriteString(stdout, text); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}

// writeRestoreWarnings prints the warnings that the server answered, once
// each, and the dev data that the restore removed or would remove.
func writeRestoreWarnings(stdout io.Writer, started []RestoreWarning, doc RestoreStatusResponse) error {
	printed := map[string]bool{}

	for _, w := range slices.Concat(started, doc.Warnings) {
		if printed[w.Code] {
			continue
		}

		printed[w.Code] = true

		if _, err := fmt.Fprintf(stdout, "warning: %s\n", w.Text); err != nil {
			return fmt.Errorf("write output: %w", err)
		}
	}

	if err := writeLeftOutJobs(stdout, doc.LeftOutJobs); err != nil {
		return err
	}

	preBackup := heldBy(doc.PreBackupID, "the backup before this restore")
	if err := writeLiveFindings(stdout, preBackup, doc.PreBackupFound); err != nil {
		return err
	}

	if err := writeLiveFindings(stdout, heldBy(doc.BackupID, "the restored backup"), doc.NotHeld); err != nil {
		return err
	}

	if err := writeRestoredJobs(stdout, doc.Jobs); err != nil {
		return err
	}

	if doc.DevData == nil {
		return nil
	}

	classes := make([]string, 0, len(doc.DevData.Classes))
	for class, n := range doc.DevData.Classes {
		classes = append(classes, fmt.Sprintf("%s %d", class, n))
	}

	slices.Sort(classes)

	_, err := fmt.Fprintf(stdout, "dev data: %d principals; %s\n", doc.DevData.Principals, strings.Join(classes, ", "))
	if err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}
