package dustpan_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e/githubfake"
	"opendustpan.org/opendustpan/internal/gitfetch"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/sourcesvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
	portsource "opendustpan.org/opendustpan/pkg/source"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

const (
	fetchRepo = "acme-org/infra"
	// fetchWait is the longest time that a test waits for the end of a fetch.
	fetchWait = 20 * time.Second
)

// fetchWorld is a server with a worker, a fake Git host that serves a repository
// with git, a connection to it, and a job that needs the code.
type fetchWorld struct {
	*jobTokenServer

	fake       *githubfake.Fake
	dir        string
	blobs      *fs.Store
	opts       []dustpan.Option
	connection string
	repository string
	job        job.ID
}

// newFetchWorld returns the world, with a worker that does not run yet. It skips the test on a machine with no git.
func newFetchWorld(t *testing.T) *fetchWorld {
	t.Helper()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git program on this machine")
	}

	w := &fetchWorld{
		jobTokenServer: nil, dir: t.TempDir(), connection: "", job: "", blobs: nil, opts: nil,
		repository: fetchRepo,
		fake: githubfake.New(t, githubfake.Config{
			AppID: "", InstallationID: "", AppSlug: "", Owner: githubfake.Account{ID: 0, Login: ""},
			User: githubfake.Account{ID: 0, Login: ""}, UserToken: "", ClassicToken: false, Permissions: nil,
			ContentsLimit: 0, Key: nil, Now: time.Now, WebhookClient: nil,
		}),
	}

	if _, err := w.fake.AddRepo(fetchRepo, map[string][]byte{"main.tf": []byte("\n")}); err != nil {
		t.Fatal(err)
	}

	if err := w.fake.ServeGit(fetchRepo, gitBackend{root: w.dir}); err != nil {
		t.Fatal(err)
	}

	repo := filepath.Join(w.dir, fetchRepo+".git")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}

	runGit(t, repo, exec.CommandContext(t.Context(), "git", "init", "--quiet", "--bare", "--initial-branch=main", "."))

	blobs, err := fs.Open(filepath.Join(t.TempDir(), "blobs"))
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := blobs.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	w.blobs = blobs

	with := func(get func(s *sqlite.Store) dustpan.Option) func(s *sqlite.Store) dustpan.Option {
		return func(s *sqlite.Store) dustpan.Option {
			opt := get(s)
			w.opts = append(w.opts, opt)

			return opt
		}
	}

	w.jobTokenServer = newJobTokenServer(t,
		with(func(s *sqlite.Store) dustpan.Option { return dustpan.WithNamespaceStore(s) }),
		with(func(*sqlite.Store) dustpan.Option { return dustpan.WithInstallation(installationName) }),
		with(func(*sqlite.Store) dustpan.Option { return dustpan.WithSecretWrapper(testWrapper(t)) }),
		with(func(s *sqlite.Store) dustpan.Option { return dustpan.WithGitHostStore(s.GitHost()) }),
		with(func(*sqlite.Store) dustpan.Option { return dustpan.WithGitHostLoopbackForTests() }),
		with(func(*sqlite.Store) dustpan.Option { return dustpan.WithGitHostRootCAs(w.fake.CertPool()) }),
		with(func(s *sqlite.Store) dustpan.Option { return dustpan.WithSecretKeyStore(s) }),
		func(*sqlite.Store) dustpan.Option { return dustpan.WithBlobStore(blobs) },
		func(*sqlite.Store) dustpan.Option { return dustpan.WithListenAddr("127.0.0.1:0") },
		func(s *sqlite.Store) dustpan.Option { return dustpan.WithIssuerStore(s.Issuer()) },
		func(s *sqlite.Store) dustpan.Option { return dustpan.WithSourceFilters(s.SourceFilters()) },
		func(s *sqlite.Store) dustpan.Option { return dustpan.SourceSnapshotsOption(s.SourceSnapshots()) },
	)

	w.connect(t)

	status, body := w.admin(t, http.MethodPost, "/api/dustpan/v1/namespaces/acme/collections", `{"name":"infra"}`)
	if status != http.StatusCreated {
		t.Fatalf("create collection = %d %s, want 201", status, body)
	}

	pool := w.createPool(t)
	w.newJobStarter(t)
	w.putState(t, "network", `{"version":4,"serial":1,"lineage":"a","outputs":{},"resources":[]}`)
	w.job = w.newJob(t, pool)

	return w
}

// runWorker runs the server, with its worker, until the end of the test, or until the
// call of the function that it returns.
func (w *fetchWorld) runWorker(t *testing.T) func() {
	t.Helper()

	ctx, stop := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan error, 1)

	go func() { done <- w.srv.Run(ctx) }()

	end := sync.OnceFunc(func() {
		stop()

		if err := <-done; err != nil {
			t.Errorf("run the server: %v", err)
		}
	})
	t.Cleanup(end)

	return end
}

// connect registers the app of the fake and makes the connection of acme.
func (w *fetchWorld) connect(t *testing.T) {
	t.Helper()

	svc, err := dustpan.GitHostService(w.opts...)
	if err != nil {
		t.Fatalf("git host service: %v", err)
	}

	entry := storetest.ServerChange(time.Unix(1, 0), "")
	entry.Subject = "operator"

	_, err = svc.PutRegistration(t.Context(), entry, forge.KindGitHub, forge.RegistrationInput{
		AppID: w.fake.AppID(), BaseURL: w.fake.URL(), PrivateKey: []byte(w.fake.PrivateKeyPEM()),
		EventSecret: bytes.Repeat([]byte("e"), sha256.Size),
	}, 0)
	if err != nil {
		t.Fatalf("register the app: %v", err)
	}

	if _, err = svc.AssignInstallation(t.Context(), entry, w.fake.InstallationID(), "acme", 0); err != nil {
		t.Fatalf("assign the installation: %v", err)
	}

	view, err := svc.CreateConnection(t.Context(), entry, "acme", forge.ConnectionInput{
		Kind: forge.KindGitHub, Auth: forge.AuthApp, InstallationID: w.fake.InstallationID(), Push: false,
	})
	if err != nil {
		t.Fatalf("create the connection: %v", err)
	}

	w.connection = view.Record.ID
}

// newJob stores a job of ada on the unit network and returns its ID.
func (w *fetchWorld) newJob(t *testing.T, pool string) job.ID {
	t.Helper()

	w.dispatchJob(t, pool, w.unitObject(t, "network"))

	var f job.Filter

	f.Namespace, f.Limit = "acme", 1

	page, err := w.st.Jobs().List(t.Context(), f)
	if err != nil || len(page.Jobs) != 1 {
		t.Fatalf("list jobs = %+v, %v; want one job", page, err)
	}

	return page.Jobs[0].ID
}

// push commits files on the branch main of the repository and returns the ID of
// the commit.
func (w *fetchWorld) push(t *testing.T, files map[string]string) string {
	t.Helper()

	work := t.TempDir()
	repo := filepath.Join(w.dir, fetchRepo+".git")

	for name, text := range files {
		path := filepath.Join(work, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	ctx := t.Context()
	for _, cmd := range []*exec.Cmd{
		exec.CommandContext(ctx, "git", "add", "--all", "."),
		exec.CommandContext(ctx, "git", "commit", "--quiet", "--allow-empty", "-m", "change"),
	} {
		cmd.Env = []string{"GIT_DIR=" + repo, "GIT_WORK_TREE=" + work}
		runGit(t, work, cmd)
	}

	return strings.TrimSpace(runGit(t, repo, exec.CommandContext(ctx, "git", "rev-parse", "HEAD")))
}

// gitBackend serves the bare repositories under root with "git http-backend", so that a
// client talks to git itself. It runs the program for one request, as a CGI program: the request goes
// in through the environment and the input, and the output is the header and the
// body of the answer.
type gitBackend struct{ root string }

// ServeHTTP implements http.Handler.
func (b gitBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var out bytes.Buffer

	cmd := exec.CommandContext(r.Context(), "git", "http-backend")
	cmd.Stdin = r.Body
	cmd.Stdout = &out
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_PROJECT_ROOT="+b.root, "GIT_HTTP_EXPORT_ALL=1", "GATEWAY_INTERFACE=CGI/1.1",
		"REQUEST_METHOD="+r.Method, "PATH_INFO="+r.URL.Path, "QUERY_STRING="+r.URL.RawQuery,
		"CONTENT_TYPE="+r.Header.Get("Content-Type"), "CONTENT_LENGTH="+strconv.FormatInt(r.ContentLength, 10),
		"HTTP_GIT_PROTOCOL="+r.Header.Get("Git-Protocol"), "REMOTE_ADDR=127.0.0.1",
	)

	// git ends with an error status after a refusal that it wrote to the answer, so
	// only a program with no output is a fault.
	if err := cmd.Run(); err != nil && out.Len() == 0 {
		w.WriteHeader(http.StatusInternalServerError)

		return
	}

	answer := bufio.NewReader(&out)

	header, err := textproto.NewReader(answer).ReadMIMEHeader()
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)

		return
	}

	status := http.StatusOK

	// The header Status of a CGI answer starts with the status code.
	if code, _, _ := strings.Cut(header.Get("Status"), " "); code != "" {
		if status, err = strconv.Atoi(code); err != nil {
			status = http.StatusBadGateway
		}
	}

	header.Del("Status")
	maps.Copy(w.Header(), header)
	w.WriteHeader(status)

	if _, err = io.Copy(w, answer); err != nil {
		return // The client closed its connection.
	}
}

// runGit runs cmd in dir with a fixed identity and no configuration of the machine.
func runGit(t *testing.T, dir string, cmd *exec.Cmd) string {
	t.Helper()

	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=core.bare", "GIT_CONFIG_VALUE_0=false",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
	), cmd.Env...)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(cmd.Args, " "), err, out)
	}

	return string(out)
}

// begin records the snapshot of commit for the job, as the start of a job does.
func (w *fetchWorld) begin(t *testing.T, commit string) (source.Snapshot, bool) {
	t.Helper()

	ns, err := w.st.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}

	s, created, err := w.st.SourceSnapshots().Begin(t.Context(), source.Request{
		Namespace: "acme", Connection: w.connection, Repository: w.repository, Commit: commit,
		Format: source.FormatSHA1,
		Filter: portsource.Filter{
			Submodules: nil, LargeFiles: nil, FailOnDenied: false, ProtectedBranches: nil,
		},
	}, string(w.job), ns.Fence())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	return s, created
}

// beginNew is begin for a commit that has no snapshot yet.
func (w *fetchWorld) beginNew(t *testing.T, commit string) source.Snapshot {
	t.Helper()

	s, created := w.begin(t, commit)
	if !created {
		t.Fatalf("the commit %s has a snapshot already", commit)
	}

	return s
}

// start starts the operation of the snapshot s and returns its ID.
func (w *fetchWorld) start(t *testing.T, s *source.Snapshot) durable.ID {
	t.Helper()

	input, err := source.FetchInput{NamespaceID: s.NamespaceID, Snapshot: s.ID, Job: string(w.job)}.Encode()
	if err != nil {
		t.Fatal(err)
	}

	op, created, err := w.st.DurableOperations().Start(t.Context(), durable.StartRequest{
		Key: source.FetchKey(s.ID), Kind: source.KindFetch, Version: source.FetchVersion, Input: input,
	})
	if err != nil || !created {
		t.Fatalf("start the fetch = created %v, %v; want a new operation", created, err)
	}

	return op.ID
}

// fetch gets commit and returns the snapshot after the end of its operation.
func (w *fetchWorld) fetch(t *testing.T, commit string) source.Snapshot {
	t.Helper()

	s, created := w.begin(t, commit)
	if !created {
		t.Fatalf("the snapshot %s is not new", s.ID)
	}

	return w.wait(t, s.ID, w.start(t, &s))
}

// waitFor waits for d, or until ctx ends.
func waitFor(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait: %w", ctx.Err())
	}
}

// until waits until the operation id is as done wants it, and returns it.
func (w *fetchWorld) until(t *testing.T, id durable.ID, done func(op *durable.Operation) bool) durable.Operation {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), fetchWait)
	defer cancel()

	var last durable.Operation

	for {
		op, err := w.st.DurableOperations().Get(ctx, id)
		if err != nil {
			t.Fatalf("the wait for the fetch: %v, the operation is %+v", err, last)
		}

		if last = op; done(&op) {
			return op
		}

		if err = waitFor(ctx, 20*time.Millisecond); err != nil {
			t.Fatalf("the wait for the fetch: %v, the operation is %+v", err, last)
		}
	}
}

// wait waits for the end of the operation id and returns the snapshot.
func (w *fetchWorld) wait(t *testing.T, snapshot string, id durable.ID) source.Snapshot {
	t.Helper()

	w.until(t, id, func(op *durable.Operation) bool {
		return op.State == durable.StateSucceeded || op.State == durable.StateFailed
	})

	got, err := w.st.SourceSnapshots().Get(t.Context(), "acme", snapshot)
	if err != nil {
		t.Fatal(err)
	}

	return got
}

// TestFetchOperation gets a commit from a fake Git host with the worker of a server:
// the connection, the token of the app, the TLS of the Git host and the git protocol
// are the ones of the server. The blob store holds the sealed pack, and the pack
// that opens has the recorded hash and the commit.
func TestFetchOperation(t *testing.T) {
	t.Parallel()

	w := newFetchWorld(t)
	w.runWorker(t)
	commit := w.push(t, map[string]string{"network/main.tf": "resource \"null_resource\" \"a\" {}\n"})

	s := w.fetch(t, commit)
	if !s.Ready || s.Failed != "" {
		t.Fatalf("the snapshot = %+v, want a ready one", s)
	}

	blobs, err := dustpan.SourceBlobs(w.blobs, w.opts...)
	if err != nil {
		t.Fatal(err)
	}

	r, err := blobs.Open(t.Context(), sourcesvc.Ref{
		NamespaceID: s.NamespaceID, Namespace: "acme", Snapshot: s.ID, Blob: s.Pack.Blob,
	})
	if err != nil {
		t.Fatalf("open the pack: %v", err)
	}

	pack, err := io.ReadAll(r)
	if closeErr := r.Close(); err != nil || closeErr != nil {
		t.Fatalf("read the pack: %v, %v", err, closeErr)
	}

	if sum := sha256.Sum256(pack); hex.EncodeToString(sum[:]) != s.Pack.SHA256 || int64(len(pack)) != s.Pack.Size {
		t.Fatalf("the pack has %d bytes with the hash %x, want %+v", len(pack), sum, s.Pack)
	}

	dir := t.TempDir()
	runGit(t, dir, exec.CommandContext(t.Context(), "git", "init", "--quiet", "--bare", "."))

	index := exec.CommandContext(t.Context(), "git", "index-pack", "--stdin")
	index.Stdin = bytes.NewReader(pack)
	runGit(t, dir, index)

	kind := exec.CommandContext(t.Context(), "git", "cat-file", "--batch-check=%(objectname) %(objecttype)")
	kind.Stdin = strings.NewReader(commit + "\n")

	if got := runGit(t, dir, kind); got != commit+" commit\n" {
		t.Fatalf("the pack holds %q, want the commit %s", got, commit)
	}
}

// TestFetchAgainAfterFailure proves that a failed fetch does not block its commit: the
// Git host does not have the commit, a person pushes it, and the next job gets
// a new snapshot whose fetch ends ready.
func TestFetchAgainAfterFailure(t *testing.T) {
	t.Parallel()

	w := newFetchWorld(t)
	w.runWorker(t)
	w.push(t, map[string]string{"main.tf": "\n"})

	repo := filepath.Join(w.dir, fetchRepo+".git")
	hidden := filepath.Join(w.dir, "hidden")

	commit := w.push(t, map[string]string{"main.tf": "resource \"null_resource\" \"b\" {}\n"})

	// The Git host loses the repository of the commit until the push.
	if err := os.Rename(repo, hidden); err != nil {
		t.Fatal(err)
	}

	runGit(t, w.dir, exec.CommandContext(t.Context(), "git", "init", "--quiet", "--bare", fetchRepo+".git"))

	first := w.fetch(t, commit)
	if first.Ready || first.Failed == "" {
		t.Fatalf("the snapshot = %+v, want a failed one", first)
	}

	if err := os.RemoveAll(repo); err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(hidden, repo); err != nil {
		t.Fatal(err)
	}

	second := w.fetch(t, commit)
	if !second.Ready || second.ID == first.ID {
		t.Fatalf("the second snapshot = %+v, want a new one that is ready", second)
	}
}

// loseFunc ends the claim c of a worker with no result for the snapshot.
type loseFunc func(ctx context.Context, ops durable.Store, c durable.Claim) error

// lose claims the operation id as another worker, and ends each claim with end.
func (w *fetchWorld) lose(t *testing.T, id durable.ID, times int, lease time.Duration, end loseFunc) {
	t.Helper()

	ops := w.st.DurableOperations()

	for range times {
		var claim durable.ClaimRequest

		claim.Owner, claim.Lease = "a-worker", lease
		claim.Kinds = []durable.Kind{source.KindFetch}

		op, err := ops.Claim(t.Context(), claim)
		if err != nil || op.ID != id {
			t.Fatalf("claim = %s, %v; want %s", op.ID, err, id)
		}

		if err = end(t.Context(), ops, op.Claim); err != nil {
			t.Fatal(err)
		}
	}
}

// TestFetchLost proves that a fetch that ended with no result does not block its commit.
// The runner ends such an operation with no call of the handler, so the snapshot has
// no result of its own.
func TestFetchLost(t *testing.T) {
	t.Parallel()

	const lease = time.Minute

	for name, tc := range map[string]struct {
		times int
		lease time.Duration
		end   loseFunc
	}{
		"a final failure that the snapshot does not have": {
			1, lease, func(ctx context.Context, ops durable.Store, c durable.Claim) error {
				return ops.Fail(ctx, c, durable.Failure{Message: "a failure", RetryAfter: 0, Final: true})
			},
		},
		"holders that stopped": {
			durable.DefaultExpiryLimit, time.Millisecond, func(ctx context.Context, _ durable.Store, _ durable.Claim) error {
				return waitFor(ctx, 5*time.Millisecond)
			},
		},
		"holders that did not renew the claim in time": {
			durable.DefaultDeadlineReleaseLimit, lease,
			func(ctx context.Context, ops durable.Store, c durable.Claim) error {
				return ops.ReleaseAtDeadline(ctx, c)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newFetchWorld(t)
			commit := w.push(t, map[string]string{"main.tf": "\n"})
			first := w.beginNew(t, commit)
			id := w.start(t, &first)

			w.lose(t, id, tc.times, tc.lease, tc.end)
			w.runWorker(t)

			if s := w.wait(t, first.ID, id); s.Ready || w.fake.Calls() != 0 {
				t.Fatalf("the snapshot = %+v after %d calls, want no fetch", s, w.fake.Calls())
			}

			if second := w.fetch(t, commit); !second.Ready || second.ID == first.ID {
				t.Errorf("the second snapshot = %+v, want a new one that is ready", second)
			}
		})
	}
}

// TestFetchInMaintenance proves that a fetch in maintenance mode waits, opens no
// connection, and goes on after the end of the maintenance.
func TestFetchInMaintenance(t *testing.T) {
	t.Parallel()

	w := newFetchWorld(t)
	s := w.beginNew(t, w.push(t, map[string]string{"main.tf": "\n"}))
	id := w.start(t, &s)

	if err := w.st.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatal(err)
	}

	calls := w.fake.Calls()

	w.runWorker(t)

	op := w.until(t, id, func(op *durable.Operation) bool { return op.Attempt > 1 })
	if op.Failures != 0 || w.fake.Calls() != calls {
		t.Errorf("in maintenance: %d failures and %d calls, want none", op.Failures, w.fake.Calls()-calls)
	}

	if err := w.st.SetState(t.Context(), maintenance.StateNormal); err != nil {
		t.Fatal(err)
	}

	if got := w.wait(t, s.ID, id); !got.Ready {
		t.Errorf("the snapshot after the maintenance = %+v, want a ready one", got)
	}
}

// TestFetchStop proves that a server that stops during a fetch gives back its claim, so
// that another worker goes on at once and the fetch has no failure.
func TestFetchStop(t *testing.T) {
	t.Parallel()

	w := newFetchWorld(t)
	s := w.beginNew(t, w.push(t, map[string]string{"main.tf": "\n"}))
	id := w.start(t, &s)
	reached := make(chan struct{})
	begin := sync.OnceFunc(func() { close(reached) })

	err := w.fake.ServeGit(fetchRepo, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		begin()
		<-r.Context().Done()
	}))
	if err != nil {
		t.Fatal(err)
	}

	stop := w.runWorker(t)

	select {
	case <-reached:
	case <-t.Context().Done():
		t.Fatal("the fetch did not reach the Git host")
	}

	stop()

	op, err := w.st.DurableOperations().Get(t.Context(), id)
	if err != nil || op.State != durable.StatePending || op.Failures != 0 || op.Expiries != 0 {
		t.Errorf("the operation after the stop = %+v, %v; want a pending one with no failure", op, err)
	}
}

// TestFetchRefusedAddress proves that the address rules apply to a fetch, and that the
// audit entry of the refusal names the job and its starter.
func TestFetchRefusedAddress(t *testing.T) {
	t.Parallel()

	w := newFetchWorld(t)
	w.runWorker(t)
	w.repository = "https://169.254.169.254/acme-org/infra.git"

	if s := w.fetch(t, strings.Repeat("ab", 20)); s.Ready || !strings.Contains(s.Failed, "not allowed") {
		t.Fatalf("the snapshot = %+v, want one that failed", s)
	}

	page, err := w.st.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatal(err)
	}

	i := slices.IndexFunc(page.Entries, func(e audit.Entry) bool { return e.Action == gitfetch.ActionFetch })
	if i < 0 {
		t.Fatal("the refused fetch has no audit entry")
	}

	if e := page.Entries[i]; e.JobID != string(w.job) || e.Subject != "ada" || e.Outcome != audit.OutcomeDenied {
		t.Errorf("the audit entry = %+v, want the job %s of ada", e, w.job)
	}
}

// TestFetchOfNoJob has an input whose job does not exist.
func TestFetchOfNoJob(t *testing.T) {
	t.Parallel()

	w := newFetchWorld(t)
	w.runWorker(t)
	w.job = "job-00000000000000000000"

	calls := w.fake.Calls()

	if s := w.fetch(t, strings.Repeat("ab", 20)); s.Failed == "" || strings.Contains(s.Failed, "attempts") ||
		w.fake.Calls() != calls {
		t.Fatalf("the snapshot = %+v with %d calls, want a final failure and no fetch", s, w.fake.Calls()-calls)
	}
}
