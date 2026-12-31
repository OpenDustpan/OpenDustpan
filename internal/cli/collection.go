package cli

// Collection subcommands of the installation API:
//
//	opendustpan collection create --server URL [--ca-file FILE] <namespace>/<name>
//	opendustpan collection list --server URL [--ca-file FILE] <namespace>
//
// create is a client of POST /api/dustpan/v1/namespaces/{namespace}/collections
// and answers 201. list is a client of GET on the same route and answers 200.
// The commands print what the server did. The exit code is 0 on success and 1
// on any refusal.

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/servertext"
	"opendustpan.org/opendustpan/pkg/collection"
	namespacedomain "opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// Shared request code of the collection and placement commands. Each command
// is a client of a route of the installation API under /api/dustpan/v1.
// The access token comes from DUSTPAN_ADMIN_TOKEN or from the file
// in DUSTPAN_ADMIN_TOKEN_FILE, never from a flag, as for namespace create.

const (
	// inventoryRequestTimeout bounds one request of the inventory commands.
	inventoryRequestTimeout = 30 * time.Second

	// inventoryAPIPrefix is the path prefix of the inventory routes that the
	// commands use.
	inventoryAPIPrefix = "/api/dustpan/v1"

	// maxInventoryIDLength bounds stable collection and placement rule IDs.
	maxInventoryIDLength = 64

	// inventoryMaxAnswerBytes caps one installation API answer that a command
	// reads.
	inventoryMaxAnswerBytes = 1 << 20

	// inventoryServerEnvVar sets the default --server value.
	inventoryServerEnvVar = "DUSTPAN_SERVER"

	// inventoryTokenFilePrivateBits are the permission bits a token file must
	// not set: group or other access of any kind.
	inventoryTokenFilePrivateBits = 0o077
)

// Sentinels of the inventory commands. Each error text names what failed and
// the one command that helps.
var (
	// ErrInventoryArguments reports a command run with a missing or invalid argument or flag.
	ErrInventoryArguments = errors.New("invalid arguments")
	// ErrInventoryNeedsServer reports a command run without --server.
	ErrInventoryNeedsServer = errors.New("needs --server")
	// ErrInventoryNoToken reports a command run without an admin token.
	ErrInventoryNoToken = errors.New("no admin token is set")
	// ErrInventoryRequest reports a request that did not get the answer that it expects.
	ErrInventoryRequest = errors.New("request failed")
	// ErrInventoryTooLarge reports a server answer above the cap of the read.
	ErrInventoryTooLarge = errors.New("server answered more data than the client reads")
	// errInventoryTokenFilePermissions reports a token file that group or other users can access.
	errInventoryTokenFilePermissions = errors.New("admin token file allows group or other access")
	// errInventoryNoCA reports a CA file that holds no certificate.
	errInventoryNoCA = errors.New("the file holds no certificate")
	// errInventoryTransport reports an HTTP transport that the client cannot clone.
	errInventoryTransport = errors.New("no HTTP transport")
)

// argumentError names what a command needs and the one command that helps.
// usage is the flags and operands of the command, without its name.
func argumentError(command, need, usage string) error {
	return fmt.Errorf("%w: %s needs %s: run opendustpan %s %s again",
		ErrInventoryArguments, command, need, command, usage)
}

// serverFlags holds the --server and --ca-file settings of the inventory
// commands.
type serverFlags struct {
	// fs is the flag set of the command. A refusal reads the source of a value
	// from it.
	fs         *flag.FlagSet
	server     string
	caFile     string
	allowTLS12 bool
}

// register registers the server flags. It returns the error of the bool
// variable of --allow-tls12 when it holds a value that is not a bool, so the
// command stops before it sends a request.
func (f *serverFlags) register(fs *flag.FlagSet) error {
	f.fs = fs
	ByFlag("server").String(fs, &f.server)
	ByFlag("ca-file").String(fs, &f.caFile)

	return ByFlag("allow-tls12").Bool(fs, &f.allowTLS12)
}

// checkServer returns the trimmed server URL of the command. An empty value
// and a value that is not a URL are errors that name the command.
func (f *serverFlags) checkServer(command string) (string, error) {
	server := strings.TrimSpace(f.server)
	if server == "" {
		return "", fmt.Errorf(
			"%w: %s needs --server: set --server (%s) to the server base URL and run opendustpan %s again",
			ErrInventoryNeedsServer,
			command,
			inventoryServerEnvVar,
			command,
		)
	}

	if err := CheckServer(ByFlag("server").SourceIn(f.fs), server); err != nil {
		return "", fmt.Errorf("%w. Then run opendustpan %s again", err, command)
	}

	return server, nil
}

// tokenFileRefusal answers the refusal of the file of the admin tokens. The
// path can be a token that was put in the wrong variable, so it is not shown.
func tokenFileRefusal(reason ReasonError, cause error) error {
	return ByEnv("DUSTPAN_ADMIN_TOKEN_FILE").Refuse(SourceEnv, reason, cause)
}

// readAdminTokenFile reads the tokens in the file at path. Like the
// key-encryption key file, it refuses a file that group or other users can
// access.
func readAdminTokenFile(path string) ([]string, error) {
	// Defense in depth: the operator names the path. The root of its
	// directory keeps the read inside that directory, and the stat below
	// refuses a file that group or other users can access.
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, tokenFileRefusal(ErrFileRead, err)
	}

	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("%s: close file: %w", "DUSTPAN_ADMIN_TOKEN_FILE", closeErr))
		}
	}()

	info, err := root.Stat(filepath.Base(path))
	if err != nil {
		return nil, tokenFileRefusal(ErrFileRead, err)
	}

	if perm := info.Mode().Perm(); perm&inventoryTokenFilePrivateBits != 0 {
		return nil, tokenFileRefusal(ErrFileMode, errInventoryTokenFilePermissions)
	}

	raw, err := root.ReadFile(filepath.Base(path))
	if err != nil {
		return nil, tokenFileRefusal(ErrFileRead, err)
	}

	var tokens []string

	for line := range strings.SplitSeq(string(raw), "\n") {
		for entry := range strings.SplitSeq(line, ",") {
			if token := strings.TrimSpace(entry); token != "" {
				tokens = append(tokens, token)
			}
		}
	}

	if len(tokens) == 0 {
		return nil, tokenFileRefusal(ErrFileNoToken, ErrInventoryNoToken)
	}

	return tokens, nil
}

// loadAdminTokens reads the admin tokens from the process environment, as
// namespace create does: the variable holds comma-separated tokens; the file
// holds tokens separated by commas or new lines. It hides the tokens from what
// the command of ctx prints.
func loadAdminTokens(ctx context.Context) ([]string, error) {
	tokens, err := readAdminTokens()
	servertext.Hide(ctx, tokens...)

	return tokens, err
}

// readAdminTokens is loadAdminTokens with no effect on the output. Only
// loadAdminTokens calls it.
func readAdminTokens() ([]string, error) {
	if raw := os.Getenv("DUSTPAN_ADMIN_TOKEN"); strings.TrimSpace(raw) != "" {
		return strings.Split(raw, ","), nil
	}

	if path := strings.TrimSpace(os.Getenv("DUSTPAN_ADMIN_TOKEN_FILE")); path != "" {
		return readAdminTokenFile(path)
	}

	return nil, fmt.Errorf(
		"%w: set %s or %s",
		ErrInventoryNoToken,
		"DUSTPAN_ADMIN_TOKEN",
		"DUSTPAN_ADMIN_TOKEN_FILE",
	)
}

// inventoryToken returns the access token of the command from
// DUSTPAN_ADMIN_TOKEN, or from the file in DUSTPAN_ADMIN_TOKEN_FILE when the
// variable is empty: the first token, as namespace create does.
func inventoryToken(ctx context.Context, command string) (string, error) {
	tokens, err := loadAdminTokens(ctx)
	if err != nil && !errors.Is(err, ErrInventoryNoToken) {
		return "", err
	}

	for _, entry := range tokens {
		if token := strings.TrimSpace(entry); token != "" {
			if strings.ContainsAny(token, "\r\n") {
				return "", argumentError(command, "an admin token without line breaks", "--help")
			}
			return token, nil
		}
	}

	return "", fmt.Errorf(
		"%w: set %s or %s and run opendustpan %s again",
		ErrInventoryNoToken,
		"DUSTPAN_ADMIN_TOKEN",
		"DUSTPAN_ADMIN_TOKEN_FILE",
		command,
	)
}

// inventoryConn is the server and the credentials of one command run.
type inventoryConn struct {
	server     string
	caFile     string
	allowTLS12 bool
	token      string
}

// inventoryCall is one request of an inventory command.
type inventoryCall struct {
	// command is the command path, for example "collection create". It names
	// the command in each error.
	command string
	method  string
	// path is the route after the server base URL, for example
	// /api/dustpan/v1/namespaces/acme/collections.
	path string
	// body is the value that is encoded as the JSON body. Nil sends no body.
	body any
	// want is the status of a successful answer.
	want int
	// out receives the decoded answer. Nil skips the decoding.
	out any
	// maxAnswer is the largest answer that the command reads, in bytes. Zero
	// takes inventoryMaxAnswerBytes.
	maxAnswer int64
}

// inventoryHTTPClient answers a client for one command run: with the trust
// pool from caFile when it is set, the system pool otherwise. rerun names the
// step that helps after a refusal.
func inventoryHTTPClient(caFile, rerun string, allowTLS12 bool) (*http.Client, error) {
	transport, err := NewClientTransport(caFile, rerun, allowTLS12, errInventoryNoCA, errInventoryTransport)
	if err != nil {
		return nil, err
	}

	return &http.Client{Timeout: inventoryRequestTimeout, Transport: transport}, nil
}

// ClientTransport selects a connection pool for each CLI request.
type ClientTransport struct {
	policy          tlspolicy.Policy
	strict, allowed *http.Transport
}

// NewClientTransport builds the transport of a CLI command. The caller supplies
// its errors for a bundle with no certificate and for an unknown transport.
func NewClientTransport(caFile, rerun string, allowTLS12 bool, noCA, badTransport error) (*ClientTransport, error) {
	var pool *x509.CertPool
	if strings.TrimSpace(caFile) != "" {
		pemData, err := os.ReadFile(strings.TrimSpace(caFile))
		if err != nil {
			return nil, fmt.Errorf("%w: %s", ByFlag("ca-file").Refuse(SourceFlag, ErrFileRead, err), rerun)
		}

		pool, err = x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}

		if !pool.AppendCertsFromPEM(pemData) {
			return nil, fmt.Errorf("%w: %s", ByFlag("ca-file").Refuse(SourceFlag, errCAFileEmpty, noCA), rerun)
		}
	}

	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("%w: check --ca-file and %s", badTransport, rerun)
	}
	policy, err := tlspolicy.New(allowTLS12, nil)
	if err != nil {
		return nil, fmt.Errorf("CLI TLS policy: %w", err)
	}

	strict := base.Clone()
	strict.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool}
	// The allowed pool is the TLS 1.2 floor. RoundTrip selects it only
	// when the policy gives a minimum below TLS 1.3 for the destination.
	// The CLI policy has no destination keys, so only --allow-tls12 can
	// select this pool.
	allowed := strict.Clone()
	allowed.TLSClientConfig.MinVersion = tls.VersionTLS12

	return &ClientTransport{policy: policy, strict: strict, allowed: allowed}, nil
}

// RoundTrip checks each destination, including the target of a redirect.
// Both connection pools keep their own immutable TLS configuration.
func (c *ClientTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	port := req.URL.Port()
	if port == "" {
		port = "443"
	}
	dest := net.JoinHostPort(req.URL.Hostname(), port)
	transport := c.strict
	if c.policy.MinVersionFor(dest) < tls.VersionTLS13 {
		transport = c.allowed
	}

	// The filter is below each command. The writers of the binary remove the
	// admin tokens again and do not rely on it.
	filtered := servertext.Transport{Next: transport, Proxy: transport.Proxy}

	resp, err := filtered.RoundTrip(req)
	if err != nil {
		return nil, tlspolicy.WrapHandshake(err, dest, "--allow-tls12")
	}

	return resp, nil
}

// inventoryDo sends call over conn and checks the status of the answer. A
// status other than want answers the server error, with the status and the
// message of the server.
func inventoryDo(ctx context.Context, conn inventoryConn, call inventoryCall) error {
	client, err := inventoryHTTPClient(conn.caFile, "run opendustpan "+call.command+" again", conn.allowTLS12)
	if err != nil {
		return err
	}

	// Defense in depth: URL checks do not contain a redirect. Do not send
	// the admin token to another route or host through a redirect.
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}

	var reader io.Reader

	if call.body != nil {
		raw, marshalErr := json.Marshal(call.body)
		if marshalErr != nil {
			return fmt.Errorf("%w: %s: encode the request: %w", ErrInventoryRequest, call.command, marshalErr)
		}

		reader = bytes.NewReader(raw)
	}

	ctx, cancel := context.WithTimeout(ctx, inventoryRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, call.method, strings.TrimSuffix(conn.server, "/")+call.path, reader)
	if err != nil {
		return fmt.Errorf(
			"%w: %s: %w: check --server and run opendustpan %s again",
			ErrInventoryRequest,
			call.command,
			err,
			call.command,
		)
	}

	req.Header.Set("Authorization", "Bearer "+conn.token)
	// Each call owns one connection. Do not leave an idle connection after
	// the command returns.
	req.Close = true

	if call.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf(
			"%w: %s: %w: check --server and run opendustpan %s again",
			ErrInventoryRequest,
			call.command,
			err,
			call.command,
		)
	}

	return readInventory(resp, call)
}

// readInventory reads the answer of call and closes its body. It checks the
// status, decodes the body into call.out, and reports a close error when
// nothing else failed.
func readInventory(resp *http.Response, call inventoryCall) error {
	err := checkInventoryAnswer(resp, call)

	if closeErr := resp.Body.Close(); err == nil && closeErr != nil {
		err = fmt.Errorf("%w: %s: close the answer: %w", ErrInventoryRequest, call.command, closeErr)
	}

	return err
}

// checkInventoryAnswer checks the status of resp against call.want and decodes
// the body into call.out.
func checkInventoryAnswer(resp *http.Response, call inventoryCall) error {
	if resp.StatusCode != call.want {
		// Neither the status nor the server text may distinguish a hidden
		// hold from a missing target. The text may also quote private input.
		if call.command == holdCommand &&
			(resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound) {
			return errHoldUnavailable
		}
		refused := decodeInventoryError(resp)

		// The names in the command are right for this answer, and the message of
		// the server holds the step that helps.
		if refused.code == errcode.JobPlanNotAvailable {
			return fmt.Errorf("%w: %s: %s", ErrInventoryRequest, call.command, refused.text)
		}

		return fmt.Errorf(
			"%w: %s: %s",
			ErrInventoryRequest,
			call.command,
			inventoryAnswerText(resp.StatusCode, refused.text, call.command),
		)
	}

	if call.out == nil {
		return nil
	}

	limit := call.maxAnswer
	if limit == 0 {
		limit = inventoryMaxAnswerBytes
	}

	if err := decodeCappedInventoryJSON(resp.Body, limit, call.out); err != nil {
		return fmt.Errorf(
			"%w: %s: %w: the server answered, so check the server log",
			ErrInventoryRequest,
			call.command,
			err,
		)
	}

	return nil
}

// inventoryRefusal is an error answer of the server. The text holds the status,
// the stable error code and the message.
type inventoryRefusal struct{ text, code string }

// decodeInventoryError keeps the stable error code with the server message.
func decodeInventoryError(resp *http.Response) inventoryRefusal {
	// Defense in depth: a server can send controls in the status text,
	// independently of its JSON error fields.
	status := cleanInventoryText(resp.Status)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, inventoryMaxAnswerBytes+1))
	if err != nil || len(raw) > inventoryMaxAnswerBytes {
		return inventoryRefusal{text: status, code: ""}
	}

	var doc struct {
		Message string `json:"message"`
		Code    string `json:"errorCode"`
	}
	if jsonErr := json.Unmarshal(raw, &doc); jsonErr != nil || doc.Message == "" {
		if text := strings.TrimSpace(string(raw)); text != "" {
			return inventoryRefusal{text: status + ": " + cleanInventoryText(text), code: ""}
		}
		return inventoryRefusal{text: status, code: ""}
	}
	if doc.Code == "" {
		return inventoryRefusal{text: status + ": " + cleanInventoryText(doc.Message), code: ""}
	}
	return inventoryRefusal{
		text: status + ": " + cleanInventoryText(doc.Code) + ": " + cleanInventoryText(doc.Message),
		code: doc.Code,
	}
}

// inventoryAnswerText returns the text of a server answer with an unexpected
// status: message, which holds the status and the message of the server once,
// and then one step that can help. The step depends on the status: a 401,
// 403 or 404 answer has its cause in the token or in the name of the request,
// so the step names that cause. Any other answer points to the server log.
func inventoryAnswerText(status int, message, command string) string {
	again := "run opendustpan " + command + " again"

	switch status {
	case http.StatusUnauthorized:
		return message + ": set DUSTPAN_ADMIN_TOKEN or DUSTPAN_ADMIN_TOKEN_FILE to a valid token and " + again
	case http.StatusForbidden:
		return message + ": ask a site administrator for a grant on this object for the token, then " + again
	case http.StatusNotFound:
		return message + ": check the namespace and the name in the command, then " + again
	}

	if status >= http.StatusBadRequest && status < http.StatusInternalServerError {
		return message
	}

	return message + ": check the server log and " + again
}

// decodeCappedInventoryJSON decodes one installation API answer from r,
// reading at most limit bytes. A larger body is an error, never a silent
// truncation.
func decodeCappedInventoryJSON(r io.Reader, limit int64, doc any) error {
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return fmt.Errorf("read server answer: %w", err)
	}

	if int64(len(raw)) > limit {
		return fmt.Errorf("%w: over %d bytes", ErrInventoryTooLarge, limit)
	}

	if err := json.Unmarshal(raw, doc); err != nil {
		return fmt.Errorf("decode server answer: %w", err)
	}

	return nil
}

func cleanInventoryText(value string) string {
	return strings.Map(func(r rune) rune {
		if ident.IsHiddenRune(r) {
			return -1
		}
		return r
	}, value)
}

func validCollectionID(id string) bool {
	return strings.HasPrefix(id, "col-") && len(id) > len("col-") && ident.Valid(id, maxInventoryIDLength)
}

// inventoryPath returns the route below inventoryAPIPrefix for the segments,
// with each segment escaped as a path segment.
func inventoryPath(segments ...string) string {
	var b strings.Builder

	b.WriteString(inventoryAPIPrefix)

	for _, seg := range segments {
		b.WriteString("/")
		b.WriteString(url.PathEscape(seg))
	}

	return b.String()
}

// writeLine prints one line of a command report and returns the write error.
func writeLine(w io.Writer, command, format string, args ...any) error {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return fmt.Errorf("%s: write output: %w", command, err)
	}

	return nil
}

// collectionEntry is one collection as the installation API answers it.
type collectionEntry struct {
	ID        string `json:"id"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// collectionCreateBody is the body of a collection create: the name.
type collectionCreateBody struct {
	Name string `json:"name"`
}

// collectionListAnswer is the answered document of a collection list.
type collectionListAnswer struct {
	Collections []collectionEntry `json:"collections"`
}

// collectionOperand is the <namespace>/<name> operand of a collection create.
type collectionOperand struct {
	namespace string
	name      string
}

// parseCollectionOperand reads the operand <namespace>/<name>. Each part must
// be non-empty, and the name must not hold a slash.
func parseCollectionOperand(operand string) (collectionOperand, error) {
	const usage = "--server <url> <namespace>/<name>"

	namespace, name, ok := strings.Cut(operand, "/")
	if !ok || namespace == "" || name == "" || strings.Contains(name, "/") {
		return collectionOperand{}, argumentError(
			"collection create",
			fmt.Sprintf("<namespace>/<name> as its argument, got %q", operand),
			usage,
		)
	}

	if err := checkCollectionNames(namespace, name); err != nil {
		return collectionOperand{}, argumentError("collection create", err.Error(), usage)
	}

	return collectionOperand{namespace: namespace, name: name}, nil
}

func checkCollectionNames(ns, name string) error {
	if _, err := namespacedomain.ParseName(ns); err != nil {
		return fmt.Errorf("namespace: %w", err)
	}
	if _, err := collection.ParseName(name); err != nil {
		return fmt.Errorf("collection: %w", err)
	}
	return nil
}

// CollectionCreateCommand answers the collection create row of the command
// table with run: a client of POST /api/dustpan/v1/namespaces/{namespace}/collections.
func CollectionCreateCommand(run RunFunc) Command {
	return Command{
		Path:     []string{commandCollection, commandCreate},
		Synopsis: "Create a collection in a namespace on the server.",
		Settings: SettingsFor("server", "ca-file", "allow-tls12"),
		Run:      run,
	}
}

// CollectionListCommand answers the collection list row of the command table
// with run: a client of GET /api/dustpan/v1/namespaces/{namespace}/collections.
func CollectionListCommand(run RunFunc) Command {
	return Command{
		Path:     []string{commandCollection, commandList},
		Synopsis: "List the collections of a namespace on the server.",
		Settings: SettingsFor("server", "ca-file", "allow-tls12"),
		Run:      run,
	}
}

// CollectionCreate runs `opendustpan collection create --server <url> <namespace>/<name>`
// and prints the created collection.
func CollectionCreate(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	const (
		command = "collection create"
		usage   = "--server <url> <namespace>/<name>"
	)

	var f serverFlags

	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { PrintUsage(fs, CollectionCreateCommand(nil).Settings) }

	if err := f.register(fs); err != nil {
		return fmt.Errorf("read settings: %w", err)
	}

	if err := Parse(fs, args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	if fs.NArg() != 1 {
		return argumentError(command, "one argument <namespace>/<name>", usage)
	}

	server, err := f.checkServer(command)
	if err != nil {
		return err
	}

	operand, err := parseCollectionOperand(fs.Arg(0))
	if err != nil {
		return err
	}

	token, err := inventoryToken(ctx, command)
	if err != nil {
		return err
	}

	var created collectionEntry

	err = inventoryDo(
		ctx,
		inventoryConn{server: server, caFile: f.caFile, allowTLS12: f.allowTLS12, token: token},
		inventoryCall{
			command: command,
			method:  http.MethodPost,
			path:    inventoryPath("namespaces", operand.namespace, "collections"),
			body:    collectionCreateBody{Name: operand.name},
			want:    http.StatusCreated,
			out:     &created, maxAnswer: 0,
		},
	)
	if err != nil {
		return err
	}

	if !validCollectionID(created.ID) {
		return fmt.Errorf("%w: no stable collection ID in the server answer: run opendustpan collection list",
			ErrInventoryRequest)
	}
	return writeLine(stdout, command, "created collection %s/%s\t%s\n", operand.namespace, operand.name, created.ID)
}

// CollectionList runs `opendustpan collection list --server <url> <namespace>`
// and prints the ID and <namespace>/<name> of each collection.
func CollectionList(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	const (
		command = "collection list"
		usage   = "--server <url> <namespace>"
	)

	var f serverFlags

	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { PrintUsage(fs, CollectionListCommand(nil).Settings) }

	if err := f.register(fs); err != nil {
		return fmt.Errorf("read settings: %w", err)
	}

	if err := Parse(fs, args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	ns, err := namespaceOperand(command, fs, usage)
	if err != nil {
		return err
	}

	server, err := f.checkServer(command)
	if err != nil {
		return err
	}

	token, err := inventoryToken(ctx, command)
	if err != nil {
		return err
	}

	var doc collectionListAnswer

	err = inventoryDo(
		ctx,
		inventoryConn{server: server, caFile: f.caFile, allowTLS12: f.allowTLS12, token: token},
		inventoryCall{
			command: command,
			method:  http.MethodGet,
			path:    inventoryPath("namespaces", ns, "collections"),
			body:    nil,
			want:    http.StatusOK,
			out:     &doc, maxAnswer: 0,
		},
	)
	if err != nil {
		return err
	}

	for _, c := range doc.Collections {
		if !validCollectionID(c.ID) {
			return fmt.Errorf("%w: no stable collection ID in the server answer: run opendustpan collection list",
				ErrInventoryRequest)
		}
		if err := checkCollectionNames(ns, c.Name); err != nil {
			return fmt.Errorf("%w: %w: run opendustpan collection list", ErrInventoryRequest, err)
		}
	}
	for _, c := range doc.Collections {
		if err := writeLine(stdout, command, "%s\t%s/%s\n", c.ID, ns, c.Name); err != nil {
			return err
		}
	}

	return nil
}
