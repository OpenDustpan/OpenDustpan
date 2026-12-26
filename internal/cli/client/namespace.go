package client

// Namespace create subcommand of the installation API (ADR 39): a client of
// POST /api/server/namespaces (ADR 17).
//
//	opendustpan namespace create --server https://dustpan.example [--ca-file ca.pem] <name>
//
// The command creates a namespace with the installation of the server as primary installation. The
// bootstrap admin token calls it on an empty installation for the first
// namespace. The access token comes from DUSTPAN_ADMIN_TOKEN or from the file
// in DUSTPAN_ADMIN_TOKEN_FILE, never from a flag. When the setting holds
// several tokens, the command uses the first one. A TLS server is trusted
// through the system store with an optional --ca-file bundle. The exit code
// is 0 on success and 1 on any refusal.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/cli"
)

// Sentinel errors of the namespace create subcommand. Each error text names
// what failed and the one command that helps.
var (
	// ErrNamespaceNeedsServer reports a namespace create run without --server.
	ErrNamespaceNeedsServer = errors.New("namespace create needs --server")
	// ErrNamespaceNoToken reports a namespace create run without an admin token.
	ErrNamespaceNoToken = errors.New("no admin token is set")
	// ErrNamespaceCreate reports a namespace that never arrived.
	ErrNamespaceCreate = errors.New("create namespace failed")
)

// namespaceRequestTimeout bounds one namespace API request.
const namespaceRequestTimeout = 30 * time.Second

// namespaceFlags holds the settings of the namespace create subcommand.
type namespaceFlags struct {
	server     string
	caFile     string
	allowTLS12 bool
}

// register registers the flags of the command. It returns the error of a
// bool variable that holds a value that is not a bool, before any request.
func (f *namespaceFlags) register(fs *flag.FlagSet) error {
	cli.ByFlag("server").String(fs, &f.server)
	cli.ByFlag("ca-file").String(fs, &f.caFile)
	allowTLS12Err := cli.ByFlag("allow-tls12").Bool(fs, &f.allowTLS12)

	return allowTLS12Err
}

// namespaceCreateRequest is the create body: the name of the namespace.
type namespaceCreateRequest struct {
	Name string `json:"name"`
}

// namespaceCreateResponse answers a created namespace: its name and primary
// installation with the failover version. The creation time is not printed.
type namespaceCreateResponse struct {
	Name                string `json:"name"`
	PrimaryInstallation string `json:"primaryInstallation"`
	FailoverVersion     int64  `json:"failoverVersion"`
}

// errNamespaceName reports a namespace create run with no name or with more
// than one argument. It matches ErrUsage, so a caller that tests for the usage
// error keeps working, and it names the problem and the one command that
// helps.
var errNamespaceName = &usageError{
	text: "namespace create needs one argument, the name of the namespace: " +
		"run opendustpan namespace create --server <url> <name> again",
}

// usageError is a usage error with its own short text.
type usageError struct {
	text string
}

// Error returns the text.
func (e *usageError) Error() string {
	return e.text
}

// Is reports that the error is the usage error.
func (e *usageError) Is(target error) bool {
	return target == ErrUsage
}

// CreateNamespace runs `opendustpan namespace create --server <url> <name>`:
// it creates a namespace through the installation API and prints it. It opens
// no database and no store: only the server opens the data (ADR 39).
func CreateNamespace(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	var f namespaceFlags

	fs := flag.NewFlagSet("namespace create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { cli.PrintUsage(fs, cli.NamespaceCreateCommand(nil).Settings) }

	if err := f.register(fs); err != nil {
		return fmt.Errorf("read settings: %w", err)
	}

	if err := cli.Parse(fs, args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	name := strings.TrimSpace(fs.Arg(0))
	if fs.NArg() != 1 || name == "" {
		return errNamespaceName
	}

	server := strings.TrimSpace(f.server)
	if server == "" {
		return fmt.Errorf(
			"%w: set --server (%s) to the server base URL and run opendustpan namespace create again",
			ErrNamespaceNeedsServer,
			BackupServerEnvVar,
		)
	}

	if err := cli.CheckServer(cli.ByFlag("server").SourceIn(fs), server); err != nil {
		return err
	}

	token, err := namespaceToken(ctx)
	if err != nil {
		return err
	}

	client, err := newBackupHTTPClient(f.caFile, "run opendustpan namespace create again", f.allowTLS12, stderr)
	if err != nil {
		return err
	}

	doc, err := postNamespace(ctx, client, server, token, name)
	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(stdout, "created namespace %s, primary installation %s\n", doc.Name, doc.PrimaryInstallation)
	if err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}

// namespaceToken returns the access token from DUSTPAN_ADMIN_TOKEN, or from
// the file in DUSTPAN_ADMIN_TOKEN_FILE when the variable is empty: the first
// token, as the server signs each token in as a distinct administrator. No
// token is an error that names both settings and the one command that helps.
func namespaceToken(ctx context.Context) (string, error) {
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
		"%w: set %s or %s and run opendustpan namespace create again",
		ErrNamespaceNoToken,
		AdminTokenEnvVar,
		AdminTokenFileEnvVar,
	)
}

// postNamespace creates name through POST /api/server/namespaces and answers
// the created namespace.
func postNamespace(
	ctx context.Context, client *http.Client, server, token, name string,
) (namespaceCreateResponse, error) {
	raw, err := json.Marshal(namespaceCreateRequest{Name: name})
	if err != nil {
		return namespaceCreateResponse{}, fmt.Errorf(
			"%w %q: %w: check the name and run opendustpan namespace create --server %s again",
			ErrNamespaceCreate,
			name,
			err,
			server,
		)
	}

	ctx, cancel := context.WithTimeout(ctx, namespaceRequestTimeout)
	defer cancel()

	req, err := buildNamespaceRequest(ctx, server, token, raw)
	if err != nil {
		return namespaceCreateResponse{}, err
	}

	resp, err := client.Do(req)
	if err != nil {
		return namespaceCreateResponse{}, fmt.Errorf(
			"%w %q: %w: check --server and run opendustpan namespace create --server %s again",
			ErrNamespaceCreate,
			name,
			err,
			server,
		)
	}

	defer func() {
		_ = resp.Body.Close() //nolint:errcheck // The body was read to completion below where it matters.
	}()

	return decodeNamespaceResponse(resp, server, name)
}

// buildNamespaceRequest builds the namespace create request for ctx.
func buildNamespaceRequest(
	ctx context.Context, server, token string, raw []byte,
) (*http.Request, error) {
	url := strings.TrimSuffix(server, "/") + "/api/server/namespaces"

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf(
			"create namespace: %w: check --server and run opendustpan namespace create --server %s again",
			err,
			server,
		)
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	return req, nil
}

// decodeNamespaceResponse reads a namespace create response: 201 with the
// namespace, else the server error with the one command that helps.
func decodeNamespaceResponse(
	resp *http.Response, server, name string,
) (namespaceCreateResponse, error) {
	if resp.StatusCode != http.StatusCreated {
		hint := "check the server log and run opendustpan namespace create --server " + server + " again"

		return namespaceCreateResponse{}, fmt.Errorf(
			"%w %q: %s",
			ErrNamespaceCreate,
			name,
			answerText(resp.StatusCode, decodeErrorAnswer(resp), hint),
		)
	}

	var doc namespaceCreateResponse

	if err := decodeCappedJSON(resp.Body, MaxClientBodyBytes, &doc); err != nil {
		return namespaceCreateResponse{}, fmt.Errorf(
			"%w %q: %w: the server created the namespace: check the server log",
			ErrNamespaceCreate,
			name,
			err,
		)
	}

	if strings.TrimSpace(doc.Name) == "" || strings.TrimSpace(doc.PrimaryInstallation) == "" {
		return namespaceCreateResponse{}, fmt.Errorf(
			"%w %q: the server answered no namespace: check the server log",
			ErrNamespaceCreate,
			name,
		)
	}

	return doc, nil
}
