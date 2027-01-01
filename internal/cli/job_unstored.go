package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"opendustpan.org/opendustpan/internal/ident"
	namespacedomain "opendustpan.org/opendustpan/pkg/namespace"
)

const (
	jobUnstoredCommand = "job unstored-state"
	jobUnstoredUsage   = "--namespace <namespace> --attempt <attempt> --invocation <invocation> <job-id>"
	jobUnstoredMax     = 32 << 20
	unstoredAnswerMax  = 4 << 20
	unstoredSHAHexLen  = 64

	unstoredFlagServer     = "server"
	unstoredFlagCAFile     = "ca-file"
	unstoredFlagAllowTLS12 = "allow-tls12"
	unstoredFlagAttempt    = "attempt"
	unstoredFlagInvocation = "invocation"
	unstoredFlagNamespace  = commandNamespace
	unstoredActionShow     = "show"
	unstoredActionRead     = "read"
	unstoredActionStore    = commandStore
)

type unstoredTarget struct {
	conn       inventoryConn
	namespace  string
	job        string
	attempt    string
	invocation string
	action     string
	out        string
	sha256     string
	version    string
}

func unstoredCommand(action, synopsis string, settings []string) Command {
	return Command{
		Path:     []string{commandJob, "unstored-state", action},
		Synopsis: synopsis,
		Settings: SettingsFor(settings...),
		Run:      JobUnstored(action),
	}
}

// JobUnstoredShowCommand declares the show subcommand.
func JobUnstoredShowCommand(run RunFunc) Command {
	c := unstoredCommand(
		unstoredActionShow,
		"Show the recovery file status of an attempt and invocation.",
		[]string{
			unstoredFlagServer,
			unstoredFlagCAFile,
			unstoredFlagAllowTLS12,
			unstoredFlagNamespace,
			unstoredFlagAttempt,
			unstoredFlagInvocation,
		},
	)
	c.Run = run

	return c
}

// JobUnstoredReadCommand declares the read subcommand.
func JobUnstoredReadCommand(run RunFunc) Command {
	c := unstoredCommand(
		unstoredActionRead,
		"Download the kept recovery file to a new file with mode 0600.",
		[]string{
			unstoredFlagServer,
			unstoredFlagCAFile,
			unstoredFlagAllowTLS12,
			unstoredFlagNamespace,
			unstoredFlagAttempt,
			unstoredFlagInvocation,
			"out",
		},
	)
	c.Run = run

	return c
}

// JobUnstoredStoreCommand declares the store subcommand.
func JobUnstoredStoreCommand(run RunFunc) Command {
	c := unstoredCommand(
		unstoredActionStore,
		"Store the kept recovery file as the next state version.",
		[]string{
			unstoredFlagServer,
			unstoredFlagCAFile,
			unstoredFlagAllowTLS12,
			unstoredFlagNamespace,
			unstoredFlagAttempt,
			unstoredFlagInvocation,
			"sha256",
			"version",
		},
	)
	c.Run = run

	return c
}

func unstoredDeclaredSettings(action string) []*Setting {
	switch action {
	case unstoredActionShow:
		return JobUnstoredShowCommand(nil).Settings
	case unstoredActionRead:
		return JobUnstoredReadCommand(nil).Settings
	case unstoredActionStore:
		return JobUnstoredStoreCommand(nil).Settings
	default:
		return nil
	}
}

type unstoredFlags struct {
	fs          *flag.FlagSet
	none        unstoredTarget
	server      serverFlags
	ns          string
	command     string
	registerErr error
}

func newUnstoredFlags(action string, stderr io.Writer) *unstoredFlags {
	f := new(unstoredFlags)
	f.command = jobUnstoredCommand + " " + action
	f.fs = flag.NewFlagSet(f.command, flag.ContinueOnError)
	f.fs.SetOutput(stderr)
	declared := unstoredDeclaredSettings(action)
	f.fs.Usage = func() {
		_, err := fmt.Fprintf(stderr, "Usage: opendustpan %s %s\n"+
			"Set DUSTPAN_ADMIN_TOKEN to an access token with job:read and the unit rights.\n",
			f.command, jobUnstoredUsage)
		if err != nil {
			return
		}
		PrintDefaults(f.fs, declared)
	}
	f.registerErr = f.server.register(f.fs)
	ByFlag(unstoredFlagNamespace).String(f.fs, &f.ns)
	f.fs.StringVar(&f.none.attempt, unstoredFlagAttempt, "", "the server-derived attempt ID")
	f.fs.StringVar(&f.none.invocation, unstoredFlagInvocation, "", "the server-derived invocation ID")
	if action == unstoredActionRead {
		f.fs.StringVar(&f.none.out, "out", "", "new file to create with mode 0600")
	}
	if action == unstoredActionStore {
		f.fs.StringVar(&f.none.sha256, "sha256", "", "the reviewed lower-case SHA-256 of the file")
		f.fs.StringVar(&f.none.version, "version", "", "the expected current state version, or empty for no state")
	}

	return f
}

func parseUnstored(ctx context.Context, args []string, stderr io.Writer, action string) (unstoredTarget, error) {
	var none unstoredTarget
	f := newUnstoredFlags(action, stderr)
	if f.registerErr != nil {
		return none, fmt.Errorf("read settings: %w", f.registerErr)
	}
	if err := Parse(f.fs, args); err != nil {
		return none, fmt.Errorf("parse flags: %w", err)
	}
	name, err := checkUnstoredArgs(f, action)
	if err != nil {
		return none, err
	}
	base, err := f.server.checkServer(f.command)
	if err != nil {
		return none, err
	}
	token, err := inventoryToken(ctx, f.command)
	if err != nil {
		return none, err
	}
	none = f.none
	none.conn = inventoryConn{server: base, caFile: f.server.caFile, allowTLS12: f.server.allowTLS12, token: token}
	none.namespace, none.job, none.action = name, f.fs.Arg(0), action

	return none, nil
}

func checkUnstoredArgs(f *unstoredFlags, action string) (string, error) {
	if f.fs.NArg() != 1 || !ident.Valid(f.fs.Arg(0), maxJobIDLength) {
		return "", argumentError(f.command, "one job ID after the flags", jobUnstoredUsage)
	}
	name, err := namespacedomain.ParseName(strings.TrimSpace(f.ns))
	if err != nil {
		return "", argumentError(f.command, "a valid --namespace", jobUnstoredUsage)
	}
	if !validUnstoredCLIID(f.none.attempt, "att-") || !validUnstoredCLIID(f.none.invocation, "inv-") {
		return "", argumentError(f.command, "server-derived --attempt and --invocation IDs", jobUnstoredUsage)
	}
	if action == unstoredActionRead && strings.TrimSpace(f.none.out) == "" {
		return "", argumentError(f.command, "--out FILE", jobUnstoredUsage)
	}
	if action == unstoredActionStore && (!validSHA256CLI(f.none.sha256) || !validVersionCLI(f.none.version)) {
		return "", argumentError(f.command, "--sha256 and --version", jobUnstoredUsage)
	}

	return name.String(), nil
}

func validUnstoredCLIID(id, prefix string) bool {
	rest, ok := strings.CutPrefix(id, prefix)
	if !ok || len(rest) != 32 {
		return false
	}
	for i := range len(rest) {
		c := rest[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}

func validSHA256CLI(s string) bool {
	if len(s) != unstoredSHAHexLen {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}

func validVersionCLI(s string) bool {
	if s == "" {
		return true
	}
	if !strings.HasPrefix(s, "sv-") || len(s) > 100 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}

	return true
}

// JobUnstored runs one job unstored-state subcommand.
func JobUnstored(action string) RunFunc {
	return func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
		target, err := parseUnstored(ctx, args, stderr, action)
		if err != nil {
			return err
		}
		command := jobUnstoredCommand + " " + action
		basePath := inventoryPath("namespaces", target.namespace, "jobs", target.job,
			"attempts", target.attempt, "invocations", target.invocation, "unstored-state")

		switch action {
		case unstoredActionShow:
			return runUnstoredShow(ctx, target, stdout)
		case unstoredActionRead:
			return runUnstoredRead(ctx, target, basePath, command, stdout)
		case unstoredActionStore:
			return runUnstoredStore(ctx, target, basePath, command, stdout)
		default:
			return argumentError(command, "show, read or store", jobUnstoredUsage)
		}
	}
}

type unstoredJobAnswer struct {
	ID            string            `json:"id"`
	UnstoredState []json.RawMessage `json:"unstoredState"`
}

type unstoredRecordAnswer struct {
	Attempt            string                `json:"attempt"`
	Invocation         string                `json:"invocation"`
	Step               string                `json:"step"`
	Result             string                `json:"result"`
	Reason             string                `json:"reason"`
	Scope              string                `json:"scope"`
	LastDurableVersion string                `json:"lastDurableVersion"`
	Size               *int64                `json:"size"`
	SHA256             string                `json:"sha256"`
	Limit              int64                 `json:"limit"`
	Late               bool                  `json:"late"`
	ReceivedAt         string                `json:"receivedAt"`
	ExpiresAt          string                `json:"expiresAt"`
	ExpiringSoon       bool                  `json:"expiringSoon"`
	ReconciledAt       string                `json:"reconciledAt"`
	Stored             *unstoredStoredAnswer `json:"stored"`
}

type unstoredStoredAnswer struct {
	Version string `json:"version"`
	By      string `json:"by"`
	At      string `json:"at"`
}

func runUnstoredShow(ctx context.Context, target unstoredTarget, stdout io.Writer) error {
	command := jobUnstoredCommand + " show"
	var raw json.RawMessage
	err := inventoryDo(ctx, target.conn, inventoryCall{
		command: command, method: http.MethodGet,
		path: inventoryPath("namespaces", target.namespace, "jobs", target.job),
		want: http.StatusOK, out: &raw, maxAnswer: unstoredAnswerMax,
		body: nil,
	})
	if err != nil {
		return err
	}
	var answer unstoredJobAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return fmt.Errorf("%w: %s: decode the job: %w", ErrInventoryRequest, command, err)
	}
	for i := range answer.UnstoredState {
		var rec unstoredRecordAnswer
		if json.Unmarshal(answer.UnstoredState[i], &rec) != nil {
			continue
		}
		if rec.Attempt == target.attempt && rec.Invocation == target.invocation {
			pretty, perr := json.MarshalIndent(rec, "", "  ")
			if perr != nil {
				return fmt.Errorf("encode the recovery file record: %w", perr)
			}
			return writeLine(stdout, command, "%s", string(pretty))
		}
	}
	return fmt.Errorf("%w: %s: no recovery file for attempt %s invocation %s", ErrInventoryRequest, command,
		target.attempt, target.invocation)
}

func runUnstoredRead(ctx context.Context, target unstoredTarget, basePath, command string, stdout io.Writer) error {
	httpClient, err := inventoryHTTPClient(
		target.conn.caFile,
		"run opendustpan "+command+" again",
		target.conn.allowTLS12,
	)
	if err != nil {
		return err
	}
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ctx, cancel := context.WithTimeout(ctx, inventoryRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		strings.TrimSuffix(target.conn.server, "/")+basePath,
		http.NoBody,
	)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInventoryRequest, command, err)
	}
	req.Header.Set("Authorization", "Bearer "+target.conn.token)
	req.Close = true
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf(
			"%w: %s: %w: check --server and run opendustpan %s again",
			ErrInventoryRequest,
			command,
			err,
			command,
		)
	}
	defer func() { ignoreUnstoredCleanupError(resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		refused := decodeInventoryError(resp)
		return fmt.Errorf("%w: %s: %s", ErrInventoryRequest, command,
			inventoryAnswerText(resp.StatusCode, refused.text, command))
	}
	file, err := os.OpenFile(target.out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("%s: create %s: %w", command, target.out, err)
	}
	n, copyErr := io.Copy(file, io.LimitReader(resp.Body, jobUnstoredMax+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		ignoreUnstoredCleanupError(os.Remove(target.out))

		return fmt.Errorf("%s: write %s: %w", command, target.out, errors.Join(copyErr, closeErr))
	}
	if n > int64(jobUnstoredMax) {
		ignoreUnstoredCleanupError(os.Remove(target.out))

		return fmt.Errorf("%w: %s: the recovery file is larger than %d bytes",
			ErrInventoryRequest, command, jobUnstoredMax)
	}
	return writeLine(stdout, command, "%s", target.out)
}

// ignoreUnstoredCleanupError discards the result of a best-effort cleanup.
func ignoreUnstoredCleanupError(error) {}

func runUnstoredStore(ctx context.Context, target unstoredTarget, basePath, command string, stdout io.Writer) error {
	var raw json.RawMessage
	err := inventoryDo(ctx, target.conn, inventoryCall{
		command: command, method: http.MethodPost, path: basePath + "/store",
		body: map[string]string{"sha256": target.sha256, "version": target.version},
		want: http.StatusOK, out: &raw, maxAnswer: unstoredAnswerMax,
	})
	if err != nil {
		return err
	}
	return writeLine(stdout, command, "%s", string(raw))
}
