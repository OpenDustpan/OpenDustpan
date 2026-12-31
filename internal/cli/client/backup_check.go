package client

// Backup check subcommand: a client of GET /api/dustpan/v1/backups/{id}/check
// (ADR 39 decision 3).
//
//	opendustpan backup check --server https://dustpan.example --backup <id> [--ca-file ca.pem]
//
// The command asks the server to check the backup in its configured target
// and prints one verdict. It opens no database and reads no target or key:
// the server reads the target (ADR 39 decision 1). It exits 0 when the
// backup is complete, else it returns the first missing or short object by
// key with exit 1.
//
// This file is client code: it must not import a store adapter, a blob
// adapter, backup-target code or key-encryption key code (ADR 39 decision 4).
// The depguard rule for internal/cli/client and the gate test in
// cmd/opendustpan fail the build when it does.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/backup"
)

// ErrBackupID reports a backup check without a backup ID. It names the
// flag, so the operator knows what to set.
var ErrBackupID = errors.New("backup id is missing: set --backup <id>")

// errBackupIDForm is a backup ID of the wrong form.
const errBackupIDForm = cli.ReasonError("set an ID that opendustpan backup printed, for example bkp-aaa")

// backupCheckFlags holds the settings of the backup check subcommand: the
// server to ask and the backup ID to check. The token comes from
// DUSTPAN_ADMIN_TOKEN, never from a flag. The target is a server setting,
// so the command sends no target.
type backupCheckFlags struct {
	server     string
	caFile     string
	allowTLS12 bool
	id         string
}

// register registers the flags of the command. It returns the error of a
// bool variable that holds a value that is not a bool, before any request.
func (f *backupCheckFlags) register(fs *flag.FlagSet) error {
	cli.ByFlag("server").String(fs, &f.server)
	cli.ByFlag("ca-file").String(fs, &f.caFile)
	allowTLS12Err := cli.ByFlag("allow-tls12").Bool(fs, &f.allowTLS12)
	cli.ByFlag("backup").String(fs, &f.id)

	return allowTLS12Err
}

// brokenBackupHelp is the help of a backup that lost an object or holds a
// changed one.
const brokenBackupHelp = "run opendustpan backup to make a new backup"

// unknownBackupHelp is the help of an ID that the installation has no record
// of.
const unknownBackupHelp = "set --backup to an ID that opendustpan backup printed"

// CheckBackupAnswer is the server answer the backup check reads: whether the
// configured target holds every object the manifest names with the recorded
// size and checksum, with the first missing, short or changed object in Error.
type CheckBackupAnswer struct {
	ExpiryCount       *int64 `json:"expiryCount"`
	LivingExpiryCount *int64 `json:"livingExpiryCount"`
	ID                string `json:"id"`
	Complete          bool   `json:"complete"`
	Error             string `json:"error"`
	// LeftOutJobs names the ended jobs whose body the backup left out.
	LeftOutJobs *backup.LeftOutJobs `json:"leftOutJobs"`
	// NotHeld is what the backup found missing or damaged and holds no copy
	// of. Only a backup before a restore can have it.
	NotHeld *LiveFindings `json:"notHeld"`
}

// BackupCheck runs `opendustpan backup check --server <url> --backup <id>`:
// it asks the server to check the backup in its configured target and prints
// one verdict. It opens no database and reads no target or key. It exits 0
// when the backup is complete, else it returns the first missing, short or
// changed object by key with exit 1.
func BackupCheck(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	var f backupCheckFlags

	fs := flag.NewFlagSet("backup check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { cli.PrintUsage(fs, cli.BackupCheckCommand(nil).Settings) }

	if err := f.register(fs); err != nil {
		return fmt.Errorf("read settings: %w", err)
	}

	if err := cli.Parse(fs, args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	if fs.NArg() != 0 {
		return ErrUsage
	}

	id := strings.TrimSpace(f.id)
	if id == "" {
		return ErrBackupID
	}

	if _, err := backup.ParseID(id); err != nil {
		return cli.ByFlag("backup").Refuse(cli.SourceFlag, errBackupIDForm, err)
	}

	server := strings.TrimSpace(f.server)
	if server == "" {
		return fmt.Errorf(
			"%w: set --server (%s) to the server base URL and run opendustpan backup check again",
			ErrBackupCheckNeedsServer,
			BackupServerEnvVar,
		)
	}

	if err := cli.CheckServer(cli.ByFlag("server").SourceIn(fs), server); err != nil {
		return err
	}

	token, err := backupTokenFor(ctx, "run opendustpan backup check again")
	if err != nil {
		return err
	}

	client, err := newBackupHTTPClient(f.caFile, "run opendustpan backup check again", f.allowTLS12, stderr)
	if err != nil {
		return err
	}

	answer, err := readBackupCheck(ctx, client, server, token, id)
	if err != nil {
		return err
	}

	return writeCheckVerdict(stdout, id, answer)
}

func writeCheckVerdict(stdout io.Writer, id string, answer CheckBackupAnswer) error {
	if !answer.Complete && answer.Error == "" && answer.NotHeld != nil {
		return writeNotHeldVerdict(stdout, id, answer)
	}

	if !answer.Complete {
		// The count goes to stdout before the verdict, so the error stays one line.
		line := backupExpiryLine(answer.ExpiryCount, answer.LivingExpiryCount)
		if _, err := io.WriteString(stdout, line); err != nil {
			return fmt.Errorf("write output: %w", err)
		}
		return checkFailure(id, answer.Error)
	}

	line := backupExpiryLine(answer.ExpiryCount, answer.LivingExpiryCount)
	if _, err := fmt.Fprintf(stdout, "backup %s is complete\n%s", id, line); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return writeLeftOutJobs(stdout, answer.LeftOutJobs)
}

// ErrBackupNotFull reports a backup before a restore that holds no copy of
// some live files, because it found them missing or damaged. Each object that
// it does hold is good, so a restore can use it.
var ErrBackupNotFull = errors.New("backup is not complete: it holds no copy of some live files, " +
	"and a restore of it leaves these files out")

// writeNotHeldVerdict prints the files that the backup holds no copy of, and
// returns ErrBackupNotFull.
func writeNotHeldVerdict(stdout io.Writer, id string, answer CheckBackupAnswer) error {
	line := backupExpiryLine(answer.ExpiryCount, answer.LivingExpiryCount)
	if _, err := io.WriteString(stdout, line); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	if err := writeLiveFindings(stdout, heldBy(id, "the backup"), answer.NotHeld); err != nil {
		return err
	}

	if err := writeLeftOutJobs(stdout, answer.LeftOutJobs); err != nil {
		return err
	}

	return fmt.Errorf("%s: %w", heldBy(id, "the backup"), ErrBackupNotFull)
}

// readBackupCheck asks the server to check the backup in its configured
// target and answers the result. The server reads the target, not the
// command. The ID travels escaped, and the body is capped, so a hostile or
// broken server cannot grow the client without bound.
func readBackupCheck(
	ctx context.Context, client *http.Client, server, token, id string,
) (CheckBackupAnswer, error) {
	var none CheckBackupAnswer

	endpoint := backupEndpoint(server, "/api/dustpan/v1/backups/"+url.PathEscape(id)+"/check")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, http.NoBody)
	if err != nil {
		return none, fmt.Errorf(
			"%w %s: %w: check --server and run opendustpan backup check again",
			ErrBackupRead,
			id,
			err,
		)
	}

	backupAuth(req, token)

	resp, err := client.Do(req)
	if err != nil {
		return none, fmt.Errorf(
			"%w %s: %w: check --server and run opendustpan backup check again",
			ErrBackupRead,
			id,
			err,
		)
	}

	defer func() {
		_ = resp.Body.Close() //nolint:errcheck // The body was read to completion below.
	}()

	if resp.StatusCode == http.StatusNotFound {
		return none, fmt.Errorf("%w %s: %s: %s", ErrBackupRead, id, decodeErrorAnswer(resp), unknownBackupHelp)
	}

	if resp.StatusCode != http.StatusOK {
		const hint = "check the server log and run opendustpan backup check again"

		return none, fmt.Errorf(
			"%w %s: %s",
			ErrBackupRead,
			id,
			answerText(resp.StatusCode, decodeErrorAnswer(resp), hint),
		)
	}

	var answer CheckBackupAnswer

	if err := decodeCappedJSON(resp.Body, MaxClientBodyBytes, &answer); err != nil {
		return none, fmt.Errorf(
			"%w %s: %w: check the server log and run opendustpan backup check again",
			ErrBackupRead,
			id,
			err,
		)
	}

	return answer, nil
}

// checkFailure returns the error of a backup that the check does not call
// complete. The text of a damaged job row gets the help of that row. The
// server text starts with the wrapping of the check, which this function
// removes before it reads the start of the text.
func checkFailure(id, text string) error {
	rest := strings.TrimSpace(text)
	if cut, ok := strings.CutPrefix(rest, "check backup "+id+": "); ok {
		rest = cut
	}

	if strings.HasPrefix(rest, backup.DamagedJobPrefix) {
		return fmt.Errorf("%w: %s: %s", backup.ErrCorrupt, text, restoreDamagedJobHelp)
	}

	// A broken backup never becomes complete. A backup that still runs or that
	// failed gives another text, and that text gets no help of a broken backup.
	if strings.HasSuffix(rest, backup.ErrCorrupt.Error()) {
		return fmt.Errorf("%w: %s: %s", backup.ErrCorrupt, text, brokenBackupHelp)
	}

	return fmt.Errorf("%w: %s", backup.ErrCorrupt, text)
}
