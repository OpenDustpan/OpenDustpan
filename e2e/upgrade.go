//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/listentest"
)

const (
	// oldServeTimeout bounds one start attempt of the previous tag binary
	// on the upgraded database: a refusal exits at once, a start without
	// the check answers /health/live.
	oldServeTimeout = 15 * time.Second
	// gitTimeout bounds a read-only git lookup of the repository.
	gitTimeout = 30 * time.Second
	// releaseTagPrefix is the prefix of a release tag. The mixed-version
	// matrix runs these tags only.
	releaseTagPrefix = "v"
	// minimumCheckSentinel names the source value that a release needs to
	// give a refusal signal: the store refuses a write below the minimum
	// binary version of the schema with it. A release tag without it
	// predates the check, so the matrix fails for the tag.
	minimumCheckSentinel = "ErrBinaryBelowMinimum"
)

// errMixedMatrix is the base error of the mixed-version matrix. Each failure
// of the matrix wraps it and names the tag or the fetch that failed.
var errMixedMatrix = errors.New("mixed-version matrix")

// BuildCurrentBinary builds cmd/opendustpan from the working tree into dir
// and returns its path, with the same flags the environments use.
func BuildCurrentBinary(ctx context.Context, tb testing.TB, dir string) string {
	tb.Helper()

	return serverBinary(ctx, tb, dir)
}

// BuildTagBinary builds cmd/opendustpan at tag into dir and returns its
// path, with the same flags as the current binary. It exports the tag with
// `git archive` into a temporary directory, so the working tree and the
// index never change.
func BuildTagBinary(ctx context.Context, tb testing.TB, tag, dir string) string {
	tb.Helper()

	out, err := MixedBuildTag(ctx, tb, tag, dir)
	if err != nil {
		tb.Fatalf("%v", err)
	}

	return out
}

// MixedBuildTag builds cmd/opendustpan at tag into dir and returns its path.
// The error names the tag and holds the log line of the failure, so a tag
// that does not build fails the matrix with its name. It exports the tag
// with `git archive` into a temporary directory, so the working tree and the
// index never change.
func MixedBuildTag(ctx context.Context, tb testing.TB, tag, dir string) (string, error) {
	tb.Helper()

	if !strings.HasPrefix(tag, releaseTagPrefix) {
		// Defense in depth: MixedTagChoice keeps release tags only; this
		// check stays so that a new caller cannot build another tag name.
		return "", fmt.Errorf("%w: %q is not a release tag", errMixedMatrix, tag)
	}

	srcDir := filepath.Join(dir, "src")

	if err := os.MkdirAll(srcDir, dirMode); err != nil {
		return "", fmt.Errorf("%w: create the source directory of tag %s: %w", errMixedMatrix, tag, err)
	}

	if err := exportTag(ctx, tb, tag, srcDir); err != nil {
		return "", fmt.Errorf("%w: the source of release tag %s did not export: %w", errMixedMatrix, tag, err)
	}

	out := filepath.Join(dir, "opendustpan-prev")

	if err := compileTagSource(ctx, tb, tag, srcDir, out); err != nil {
		return "", fmt.Errorf("%w: %w", errMixedMatrix, err)
	}

	return out, nil
}

// GitTopLevel returns the top level of the repository the test runs in.
// It only reads, so the working tree and the index never change.
func GitTopLevel(ctx context.Context, tb testing.TB) string {
	tb.Helper()

	buildCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	cmd := exec.CommandContext(buildCtx, "git", "rev-parse", "--show-toplevel")

	out, err := cmd.Output()
	if err != nil {
		tb.Fatalf("git rev-parse --show-toplevel: %v", err)
	}

	return strings.TrimSpace(string(out))
}

// ReleaseTags returns every tag of the repository in version order, whether
// or not it names a release and whether or not it is an ancestor of HEAD. It
// returns nothing when the repository has no tag. MixedTagChoice narrows the
// list to the tags that the matrix runs.
func ReleaseTags(ctx context.Context, tb testing.TB) []string {
	tb.Helper()

	runCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "git", "tag", "--list", "--sort=version:refname")
	cmd.Dir = GitTopLevel(ctx, tb)

	out, err := cmd.Output()
	if err != nil {
		tb.Fatalf("git tag --list: %v", err)
	}

	return tagLines(out)
}

// AncestorReleaseTags returns the release tags that are ancestors of HEAD,
// in version order. A tag that is not an ancestor of HEAD is not in the
// list, and neither is a tag that does not name a release.
func AncestorReleaseTags(ctx context.Context, tb testing.TB) []string {
	tb.Helper()

	runCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "git", "tag", "--merged", "HEAD", "--list", releaseTagPrefix+"*",
		"--sort=version:refname")
	cmd.Dir = GitTopLevel(ctx, tb)

	out, err := cmd.Output()
	if err != nil {
		tb.Fatalf("git tag --merged HEAD: %v", err)
	}

	return tagLines(out)
}

// tagLines splits the output of `git tag` into its tag names without their
// spaces.
func tagLines(out []byte) []string {
	tags := []string{}

	for raw := range strings.Lines(strings.TrimSpace(string(out))) {
		if tag := strings.TrimSpace(raw); tag != "" {
			tags = append(tags, tag)
		}
	}

	return tags
}

// FetchState names the fetch state of the clone that the tag list came from.
type FetchState int

const (
	// FetchFull is a full clone: git fetched every tag, so an empty tag list
	// means that the repository has no release tag.
	FetchFull FetchState = iota
	// FetchShallow is a shallow clone: git may hold a tag that the clone does
	// not show, so an empty tag list is an incomplete fetch.
	FetchShallow
)

// RepositoryFetch reports the fetch state of the clone. A shallow clone can
// hide a release tag that the repository holds, so an empty tag list needs
// this answer.
func RepositoryFetch(ctx context.Context, tb testing.TB) FetchState {
	tb.Helper()

	runCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "git", "rev-parse", "--is-shallow-repository")
	cmd.Dir = GitTopLevel(ctx, tb)

	out, err := cmd.Output()
	if err != nil {
		return FetchFull
	}

	if strings.TrimSpace(string(out)) == "true" {
		return FetchShallow
	}

	return FetchFull
}

// MixedTagFetchError returns the error that the harness fails with when a
// clone shows no release tag, or nil when the fetch is complete. A shallow
// clone fetched no tag, so its empty list is an incomplete fetch and not a
// repository before its first tag.
func MixedTagFetchError(fetch FetchState) error {
	if fetch != FetchShallow {
		return nil
	}

	return fmt.Errorf("%w: no release tag is reachable from HEAD and the clone is shallow: "+
		"fetch every tag with `git fetch --tags` and full history, then run the test again", errMixedMatrix)
}

// MixedTagChoice returns the newest count release tags of all that are
// ancestors of HEAD, in the version order of all. It keeps the order of all,
// ignores a tag without the release prefix, and ignores a tag that isAncestor
// reports as no ancestor of HEAD.
func MixedTagChoice(all []string, count int, isAncestor func(tag string) bool) []string {
	kept := make([]string, 0, len(all))

	for _, tag := range all {
		if !strings.HasPrefix(tag, releaseTagPrefix) {
			continue
		}

		if !isAncestor(tag) {
			continue
		}

		kept = append(kept, tag)
	}

	if count <= 0 {
		return []string{}
	}

	if len(kept) <= count {
		return kept
	}

	return kept[len(kept)-count:]
}

// MixedTagReport returns the log line that the matrix prints for the release
// tags it runs: the count and the names. With no tag it says that the peer
// is a second process of the current binary, so the run never skips a
// missing tag silently.
func MixedTagReport(tags []string) string {
	if len(tags) == 0 {
		return "mixed-version matrix ran over 0 tags: no release tag is reachable from HEAD, " +
			"so the peer is a second process of the current binary"
	}

	return fmt.Sprintf("mixed-version matrix ran over %d tags: %s", len(tags), strings.Join(tags, ", "))
}

// MixedMinimumTagError returns the error that fails the matrix when the
// release at tag predates the minimum binary version check of the schema: a
// tag without the check gives no refusal signal, so the matrix cannot show
// that the tag refuses a raised minimum.
func MixedMinimumTagError(tag string) error {
	return fmt.Errorf("%w: the release tag %s predates the minimum binary version check "+
		"of the database schema, so it gives no refusal signal", errMixedMatrix, tag)
}

// TagHasMinimumCheck reports whether the release at tag holds the minimum
// binary version check of the schema: the value of a write below the
// minimum. A release without the check gives no refusal signal, so the
// matrix fails for it.
func TagHasMinimumCheck(ctx context.Context, tb testing.TB, tag string) bool {
	tb.Helper()

	if !strings.HasPrefix(tag, releaseTagPrefix) {
		// Defense in depth: MixedTagChoice keeps release tags only; this
		// check stays so that a new caller cannot pass a name that git reads
		// as an option.
		return false
	}

	return RefHasMinimumCheck(ctx, tb, tag)
}

// RefHasMinimumCheck reports whether the tree of ref holds the minimum binary
// version check of the schema. The ref is any revision that git reads: the
// tag of a release, or a tree of the repository. It reads with `git grep`, so
// the working tree and the index never change.
func RefHasMinimumCheck(ctx context.Context, tb testing.TB, ref string) bool {
	tb.Helper()

	if ref == "" || strings.HasPrefix(ref, "-") {
		// Defense in depth: callers pass release tags and HEAD trees only;
		// this check stays so that a hostile ref cannot become an option of
		// the git grep command.
		return false
	}

	runCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	// The ref joins the argument list of the command, so the command name
	// stays the fixed "git" of this suite.
	cmd := exec.CommandContext(runCtx, "git")
	cmd.Args = append(cmd.Args, "grep", "-q", "-e", minimumCheckSentinel, ref)
	cmd.Dir = GitTopLevel(ctx, tb)

	return cmd.Run() == nil
}

// exportTag writes `git archive <tag>` into srcDir. Archive never touches
// the working tree or the index. It runs at the top level of the
// repository: the test binary runs in the package directory, and from there
// `git archive` would export only that directory.
func exportTag(ctx context.Context, tb testing.TB, tag, srcDir string) error {
	tb.Helper()

	buildCtx, cancel := context.WithTimeout(ctx, binaryBuildTimeout)
	defer cancel()

	//nolint:gosec // The tag comes from git describe of this repository.
	archive := exec.CommandContext(buildCtx, "git", "archive", "--format=tar", tag)
	archive.Dir = GitTopLevel(ctx, tb)

	var exported bytes.Buffer

	archive.Stdout = &exported
	archive.Stderr = &exported

	if err := archive.Run(); err != nil {
		return fmt.Errorf("git archive: %w\n%s", err, exported.String())
	}

	//nolint:gosec // Tar extracts the archive exported above into a temporary directory.
	untar := exec.CommandContext(buildCtx, "tar", "-x", "-C", srcDir)
	untar.Stdin = &exported

	var untarOut bytes.Buffer

	untar.Stdout = &untarOut
	untar.Stderr = &untarOut

	if err := untar.Run(); err != nil {
		return fmt.Errorf("extract the tag: %w\n%s", err, untarOut.String())
	}

	return nil
}

// compileTagSource compiles the exported source at srcDir into out. The
// error names the release tag and holds the build output.
func compileTagSource(ctx context.Context, tb testing.TB, tag, srcDir, out string) error {
	tb.Helper()

	buildCtx, cancel := context.WithTimeout(ctx, binaryBuildTimeout)
	defer cancel()

	//nolint:gosec // The suite builds its own server from the exported tag.
	cmd := exec.CommandContext(
		buildCtx,
		"go",
		"build",
		"-o",
		out,
		"opendustpan.org/opendustpan/cmd/opendustpan",
	)
	cmd.Dir = srcDir

	var buildOut bytes.Buffer

	cmd.Stdout = &buildOut
	cmd.Stderr = &buildOut

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("the server of release tag %s did not build: %w\n%s", tag, err, buildOut.String())
	}

	return nil
}

// NewEnvWithBinary starts the server binary at binPath on a fresh database
// with the Namespace namespace, and prepares an empty home directory and a
// scratch project. The namespace is created through the server API, as NewEnv
// does, so the create flags are those that binPath accepts. Unlike NewEnv it
// never opens the database with the current store code, so an older binary
// migrates the database to its own schema first. The server field stays nil:
// seed helpers that need a direct store handle do not work on this
// environment, while CLI steps, API calls, RunBinary, StopServer and
// StartServer work as usual.
func NewEnvWithBinary(ctx context.Context, tb testing.TB, cli Install, store Store, binPath string) *Env {
	tb.Helper()

	dir := tb.TempDir()
	token := newToken(tb)
	tokenB := newToken(tb)
	rec := newRecorder()
	in := envInput{
		tb:                     tb,
		cli:                    cli,
		store:                  store,
		dir:                    dir,
		token:                  token,
		tokenB:                 tokenB,
		rec:                    rec,
		deltaCutoff:            0,
		sinkSenders:            nil,
		auditSinks:             nil,
		claimTiming:            false,
		issuer:                 nil,
		ldap:                   nil,
		ldapGroups:             false,
		storedLDAP:             nil,
		disableJournaling:      false,
		ipAllowlists:           false,
		signIn:                 false,
		signInSecretInVariable: false,
		signInRealTime:         false,
		passkeys:               false,
		journalRefuser:         nil,
		journalCap:             nil,
		overTLS:                tlsForTool(cli),
	}

	return newBinaryEnvWithBin(ctx, in, binPath)
}

// plainBackendConfig returns the backend settings of a binary environment
// with no blob store, no backup target and every feature switch off.
func plainBackendConfig(binPath, dbURL, blobDir, tokens string, cert backendCert) backendConfig {
	return backendConfig{
		signIn:            nil,
		ldap:              nil,
		disableJournaling: false,
		bin:               binPath,
		dbURL:             dbURL,
		blobDir:           blobDir,
		blobStore:         "",
		s3Endpoint:        "",
		backupTarget:      "",
		certFile:          cert.cert,
		keyFile:           cert.key,
		tokens:            tokens,
		deltaCutoff:       0,
		auditChain:        "",
		freshAuthEnabled:  "",
		components:        "",
		instanceName:      "",
		publicURL:         "",
		auditSinks:        nil,
		serverEnv:         nil,
	}
}

// reserveDatabase returns a fresh database URL without opening it: a
// temporary SQLite path, or a fresh PostgreSQL schema that is dropped when
// the test ends.
func reserveDatabase(ctx context.Context, tb testing.TB, store Store, dir string) string {
	tb.Helper()

	switch store {
	case StoreSQLite:
		return "sqlite:" + filepath.Join(dir, "dustpan.db")
	case StorePostgres:
		base := PostgresURL()
		if base == "" {
			tb.Fatalf("set %s to run the PostgreSQL suite", postgresURLEnv)
		}

		schema := randomSchema(tb)
		createSchema(ctx, tb, base, schema)
		tb.Cleanup(func() { dropSchema(context.WithoutCancel(ctx), tb, base, schema) })

		return schemaURL(tb, base, schema)
	default:
		tb.Fatalf("unknown store: %s", store)

		return ""
	}
}

// newBinaryEnvWithBin starts binPath on a reserved database and returns the
// environment. The binary itself creates the namespace and migrates the
// database.
func newBinaryEnvWithBin(ctx context.Context, in envInput, binPath string) *Env {
	tb := in.tb
	tb.Helper()

	cert := writeBackendCert(tb, in.dir)
	blobDir := filepath.Join(in.dir, "blobs")
	dbURL := reserveDatabase(ctx, tb, in.store, in.dir)

	cfg := plainBackendConfig(binPath, dbURL, blobDir, in.token+","+in.tokenB, cert)
	handle, backendURL := startBinaryBackend(ctx, tb, cfg)
	createFirstNamespaceViaBinary(ctx, tb, cfg, backendURL)

	proxy := startRecordingProxy(tb, in.rec, backendURL)

	client := proxy.Client()
	client.Timeout = commandTimeout
	env := &Env{
		owner:      tb,
		dbURL:      "",
		URL:        proxy.URL,
		Recorder:   in.rec,
		cli:        in.cli,
		store:      in.store,
		client:     client,
		inprocess:  nil,
		blobs:      openBlobStoreAt(tb, blobDir),
		blobName:   blobFS,
		s3Endpoint: "",
		token:      in.token,
		tokenB:     in.tokenB, memberToken: "",
		home:          filepath.Join(in.dir, "home"),
		project:       filepath.Join(in.dir, "project"),
		remoteProject: "",
		steps:         nil,
		skipped:       nil,
		tls:           true,
		binPath:       binPath,
		backupDir:     "",
		backendCfg:    cfg,
		backendPort:   handle.port,
		backendCmd:    handle.cmd,
		backendLogs:   handle.logs,
		ha:            nil,
		certBundle:    "",
		dbProxy:       nil,
		signIn:        nil,
	}

	for _, d := range []string{env.home, env.project} {
		if err := os.MkdirAll(d, dirMode); err != nil {
			tb.Fatalf("create %s: %v", d, err)
		}
	}

	env.write(tb, filepath.Join(env.project, "Pulumi.yaml"), pulumiProject)
	env.writeTofuFiles(tb, proxy)

	// The installation API made the first namespace, and it adds no
	// catch-all placement rule, so the harness adds the rule that the
	// in-process server gets from the API create. The check reads the rule
	// list first: an old binary that predates the placement routes places
	// every unit without a rule, so it gets no seed.
	if placementRoutesServed(ctx, tb, env, Namespace) {
		env.SeedCatchAllPlacement(ctx, tb, Namespace)
	}

	return env
}

// placementRoutesServed reports whether the serving binary answers the
// placement rule list of ns. A caller seeds the catch-all rule only when it
// does. A binary that predates the placement routes places every unit
// without a rule, so the seed is left out and the test says so. Any other
// status fails the test: the run cannot judge the binary from it.
func placementRoutesServed(ctx context.Context, tb testing.TB, env *Env, ns string) bool {
	tb.Helper()

	path := "/api/dustpan/v1/namespaces/" + ns + "/placement-rules"

	status, body, err := env.serverStatus(ctx, env.token, http.MethodGet, path, "")
	if err != nil {
		tb.Fatalf("GET %s: %v", path, err)
	}

	switch status {
	case http.StatusOK:
		return true
	case http.StatusNotFound:
		tb.Logf("the binary answers %d for %s: it predates the placement routes", status, path)

		return false
	default:
		tb.Fatalf("GET %s answers %d, want %d or %d (%s)", path, status, http.StatusOK, http.StatusNotFound, body)

		return false
	}
}

// SetServerBinary switches the binary the next StartServer and RunBinary
// use, so one environment can restart an upgraded database with another
// binary on the same port, database and blob directory.
func (e *Env) SetServerBinary(path string) {
	e.binPath = path
	e.backendCfg.bin = path
}

// SetAuditChain sets the --audit-chain value that the next StartServer
// uses: on or off.
func (e *Env) SetAuditChain(setting string) {
	e.backendCfg.auditChain = setting
}

// SetFreshAuthEnabled sets the --fresh-auth-enabled value that the next
// StartServer uses: true or false. Empty starts the server without the option.
func (e *Env) SetFreshAuthEnabled(setting string) {
	e.backendCfg.freshAuthEnabled = setting
}

// SetComponents sets the --components value of the next StartServer of a single
// server. "" keeps the default of the server: every component.
func (e *Env) SetComponents(raw string) {
	e.backendCfg.components = raw
}

// SetInstanceName sets the --instance-name value that the next StartServer
// uses. Empty starts the server with no instance name.
func (e *Env) SetInstanceName(name string) {
	e.backendCfg.instanceName = name
}

// SetServerEnv sets the NAME=value pairs that the next StartServer adds to the
// environment of the server. A pair replaces the variable of the same name, so
// a step gives the server other admin tokens. No pair removes the earlier ones.
func (e *Env) SetServerEnv(pairs ...string) {
	e.backendCfg.serverEnv = pairs
}

// TryServe runs binPath `serve` once on the database, blob directory and
// certificate of the environment and returns what it printed. The server picks
// its own port, so a port in use never looks like a refusal of serve. The
// environment server must be stopped first. A refusal exits at once with a
// non-zero code; a binary without the schema check starts and answers
// /health/live, in which case TryServe stops it and returns exit code 0.
func (e *Env) TryServe(ctx context.Context, tb testing.TB, binPath string) BinaryResult {
	tb.Helper()

	if e.backendCmd != nil {
		tb.Fatalf("TryServe: the server still runs")
	}

	cfg := e.backendCfg
	cfg.bin = binPath

	//nolint:gosec // The binary is built from this repository by the suite itself.
	cmd := exec.CommandContext(ctx, binPath, serveArgs(cfg, "0")...)
	cmd.Env = backendServeEnv(cfg.tokens, cfg.dbURL)

	var stdout, stderr lockedBuffer

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		tb.Fatalf("start server binary: %v", err)
	}

	done := make(chan error, 1)

	go func() { done <- cmd.Wait() }()

	tb.Cleanup(func() {
		_ = cmd.Process.Kill() //nolint:errcheck // The probe process ends with the kill signal.
		select {
		case killErr := <-done:
			_ = killErr // The kill signal ends the process, so Wait reports it.
		default:
		}
	})

	deadline := time.Now().Add(oldServeTimeout)

	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			return serveResult(stdout.String(), stderr.String(), err)
		default:
		}

		port, bound := listentest.PortFromLogs(stdout.String() + stderr.String())
		if bound && probeHealth(ctx, port) {
			_ = cmd.Process.Kill() //nolint:errcheck // The started probe server ends here.
			killErr := <-done
			_ = killErr // The kill signal ends the process, so Wait reports it.

			return BinaryResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: 0}
		}

		timer := time.NewTimer(binaryStartPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = cmd.Process.Kill() //nolint:errcheck // The context ends the probe.
			killErr := <-done
			_ = killErr // The kill signal ends the process, so Wait reports it.

			tb.Fatalf("context done while probing the old binary")

			return BinaryResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: 1}
		case <-timer.C:
		}
	}

	_ = cmd.Process.Kill() //nolint:errcheck // A start without the check never exits itself.
	killErr := <-done
	_ = killErr // The kill signal ends the process, so Wait reports it.

	return BinaryResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: 0}
}

// serveResult converts the wait outcome of a refused start into a result:
// a non-zero exit is a result, not a test failure.
func serveResult(stdout, stderr string, err error) BinaryResult {
	if err == nil {
		return BinaryResult{Stdout: stdout, Stderr: stderr, ExitCode: 0}
	}

	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return BinaryResult{Stdout: stdout, Stderr: stderr, ExitCode: exitErr.ExitCode()}
	}

	return BinaryResult{Stdout: stdout, Stderr: stderr, ExitCode: 1}
}

// probeHealth reports whether /health/live on port answers 204.
func probeHealth(ctx context.Context, port string) bool {
	//nolint:gosec // The probe dials the test backend on loopback.
	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13},
		},
		Timeout: commandTimeout,
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://127.0.0.1:"+port+"/health/live", http.NoBody)
	if err != nil {
		return false
	}

	resp, err := client.Do(req)
	if err != nil {
		return false
	}

	defer func() {
		_ = resp.Body.Close() //nolint:errcheck // The health body is empty; only the status matters.
	}()

	return resp.StatusCode == http.StatusNoContent
}

// HasSchemaRefusal reports whether combined server output holds a schema
// refusal: the minimum binary version refusal, which names the binary version
// and the schema minimum, or the newer-schema refusal of binaries from before
// the minimum, which names the database and binary schema versions.
func HasSchemaRefusal(output string) bool {
	minimum := strings.Contains(output, "is below") &&
		strings.Contains(output, "the minimum binary version of the database schema")
	newer := strings.Contains(output, "database schema version") &&
		strings.Contains(output, "is newer than binary schema version")

	return minimum || newer
}

// peerPulumiProject is the scratch program of a peer. It holds no stack
// reference: the service secrets manager of a stack records the URL of the
// server that made the stack, so a peer on another address cannot read the
// stack "other" that the first server made. Behind one public URL the
// servers share the address, and this limit does not apply.
const peerPulumiProject = "name: " + Project + "\nruntime: yaml\n"

// StartPeer starts the server binary at binPath next to the server of e, on
// the same database, blob directory, certificate and tokens, and returns an
// environment that reaches the peer. Both servers serve at the same time.
// The peer has its own port, recording proxy, home directory and scratch
// project, so CLI steps on the peer never touch the files of e. The peer
// migrates the database at its own start, as the binary does. It needs
// E2E_SERVER=binary and a running server in e. A peer that the binary
// refuses fails the test: use TryPeer to check a refusal.
func (e *Env) StartPeer(ctx context.Context, tb testing.TB, binPath string) *Env {
	tb.Helper()

	if e.binPath == "" || e.backendCmd == nil {
		tb.Fatalf("StartPeer needs E2E_SERVER=binary and a running server")
	}

	cfg := e.backendCfg
	cfg.bin = binPath

	handle, backendURL := startBinaryBackend(ctx, tb, cfg)
	rec := newRecorder()
	proxy := startRecordingProxy(tb, rec, backendURL)

	client := proxy.Client()
	client.Timeout = commandTimeout

	dir := tb.TempDir()
	peer := *e
	peer.owner = tb
	peer.URL = proxy.URL
	peer.Recorder = rec
	peer.client = client
	peer.home = filepath.Join(dir, "home")
	peer.project = filepath.Join(dir, "project")
	peer.steps = nil
	peer.binPath = binPath
	peer.backendCfg = cfg
	peer.backendPort = handle.port
	peer.backendCmd = handle.cmd
	peer.backendLogs = handle.logs

	for _, d := range []string{peer.home, peer.project} {
		if err := os.MkdirAll(d, dirMode); err != nil {
			tb.Fatalf("create %s: %v", d, err)
		}
	}

	peer.write(tb, filepath.Join(peer.project, "Pulumi.yaml"), peerPulumiProject)
	peer.writeTofuFiles(tb, proxy)

	return &peer
}

// TryPeer starts the server binary at binPath next to the server of e, on
// the same database, and reports how it ended. A refusal exits at once with
// a non-zero code. A binary that starts answers /health/live; TryPeer then
// stops it and returns exit code 0. The server of e keeps running. It needs
// E2E_SERVER=binary.
func (e *Env) TryPeer(ctx context.Context, tb testing.TB, binPath string) BinaryResult {
	tb.Helper()

	if e.binPath == "" || e.backendCmd == nil {
		tb.Fatalf("TryPeer needs E2E_SERVER=binary and a running server")
	}

	cfg := e.backendCfg
	cfg.bin = binPath

	//nolint:gosec // The binary is built from this repository by the suite itself.
	cmd := exec.CommandContext(ctx, binPath, serveArgs(cfg, "0")...)
	cmd.Env = append(backendServeEnv(cfg.tokens, cfg.dbURL), journalingServeEnv(cfg)...)

	var out lockedBuffer

	cmd.Stdout = &out
	cmd.Stderr = &out

	if err := cmd.Start(); err != nil {
		tb.Fatalf("start peer binary: %v", err)
	}

	done := make(chan error, 1)

	go func() { done <- cmd.Wait() }()

	stop := func() {
		_ = cmd.Process.Kill() //nolint:errcheck // The probe process ends with the kill signal.
		killErr := <-done
		_ = killErr // The kill signal ends the process, so Wait reports it.
	}

	deadline := time.Now().Add(oldServeTimeout)

	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			return peerResult(out.String(), err)
		default:
		}

		if port, ok := listentest.PortFromLogs(out.String()); ok && probeHealth(ctx, port) {
			stop()

			return BinaryResult{Stdout: out.String(), Stderr: "", ExitCode: 0}
		}

		timer := time.NewTimer(binaryStartPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			stop()
			tb.Fatalf("context done while probing the peer binary")

			return BinaryResult{Stdout: out.String(), Stderr: "", ExitCode: 1}
		case <-timer.C:
		}
	}

	stop()
	tb.Fatalf("the peer binary neither exited nor answered /health/live in %s:\n%s", oldServeTimeout, out.String())

	return BinaryResult{Stdout: out.String(), Stderr: "", ExitCode: 1}
}

// peerResult converts the wait outcome of a peer start into a result: a
// non-zero exit is a result, not a test failure.
func peerResult(output string, err error) BinaryResult {
	return serveResult(output, "", err)
}
