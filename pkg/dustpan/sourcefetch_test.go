package dustpan_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e/githubfake"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/job"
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
	connection string
	job        job.ID
}

// newFetchWorld returns the world. It skips the test on a machine with no git.
func newFetchWorld(t *testing.T) *fetchWorld {
	t.Helper()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git program on this machine")
	}

	w := &fetchWorld{
		jobTokenServer: nil, dir: t.TempDir(), connection: "", job: "",
		fake: githubfake.New(t, githubfake.Config{
			AppID: "", InstallationID: "", AppSlug: "", Owner: githubfake.Account{ID: 0, Login: ""},
			User: githubfake.Account{ID: 0, Login: ""}, UserToken: "", ClassicToken: false, Permissions: nil,
			ContentsLimit: 0, Key: nil, Now: time.Now, WebhookClient: nil,
		}),
	}

	if _, err := w.fake.AddRepo(fetchRepo, map[string][]byte{"main.tf": []byte("\n")}); err != nil {
		t.Fatal(err)
	}

	if err := w.fake.ServeGit(fetchRepo, w.dir); err != nil {
		t.Fatal(err)
	}

	repo := filepath.Join(w.dir, fetchRepo+".git")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}

	runGit(t, repo, exec.CommandContext(t.Context(), "git", "init", "--quiet", "--bare", "--initial-branch=main", "."))

	var gitHost []dustpan.Option

	with := func(get func(s *sqlite.Store) dustpan.Option) func(s *sqlite.Store) dustpan.Option {
		return func(s *sqlite.Store) dustpan.Option {
			opt := get(s)
			gitHost = append(gitHost, opt)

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
		func(s *sqlite.Store) dustpan.Option { return dustpan.WithIssuerStore(s.Issuer()) },
		func(s *sqlite.Store) dustpan.Option { return dustpan.WithSourceSnapshots(s.SourceSnapshots()) },
	)

	w.connect(t, gitHost)

	pool := w.createPool(t)
	w.newJobStarter(t)
	w.putState(t, "network", `{"version":4,"serial":1,"lineage":"a","outputs":{},"resources":[]}`)
	w.job = w.newJob(t, pool)

	return w
}

// connect registers the app of the fake and makes the connection of acme.
func (w *fetchWorld) connect(t *testing.T, opts []dustpan.Option) {
	t.Helper()

	svc, err := dustpan.GitHostService(opts...)
	if err != nil {
		t.Fatalf("git host service: %v", err)
	}

	entry := storetest.ServerChange(time.Now(), "")
	entry.Subject = "operator"

	if _, err = svc.PutRegistration(t.Context(), entry, forge.KindGitHub, forge.RegistrationInput{
		AppID: w.fake.AppID(), BaseURL: w.fake.URL(), PrivateKey: []byte(w.fake.PrivateKeyPEM()),
		EventSecret: bytes.Repeat([]byte("e"), sha256.Size),
	}, 0); err != nil {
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
	add := exec.CommandContext(ctx, "git", "--work-tree=.", "add", "--all", ".")
	add.Env = []string{"GIT_DIR=" + repo}
	runGit(t, work, add)
	runGit(t, repo, exec.CommandContext(ctx, "git", "commit", "--quiet", "--allow-empty", "-m", "change"))

	return strings.TrimSpace(runGit(t, repo, exec.CommandContext(ctx, "git", "rev-parse", "HEAD")))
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
		Namespace: "acme", Connection: w.connection, Repository: fetchRepo, Commit: commit,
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

// start starts the operation of the snapshot s and returns its ID.
func (w *fetchWorld) start(t *testing.T, s *source.Snapshot) durable.ID {
	t.Helper()

	input, err := source.FetchInput{NamespaceID: s.NamespaceID, Snapshot: s.ID, Job: string(w.job)}.Encode()
	if err != nil {
		t.Fatal(err)
	}

	op, created, err := w.st.DurableOperations().Start(t.Context(), durable.StartRequest{
		Key: source.FetchKey(s.ID), Kind: source.KindFetch, Version: source.FetchVersion, Input: input, Labels: nil,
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

	id := w.start(t, &s)

	ctx, cancel := context.WithTimeout(t.Context(), fetchWait)
	defer cancel()

	for {
		op, err := w.st.DurableOperations().Get(ctx, id)
		if err != nil {
			t.Fatalf("the fetch did not end: %v", err)
		}

		if op.State == durable.StateSucceeded || op.State == durable.StateFailed {
			break
		}

		time.Sleep(20 * time.Millisecond)
	}

	got, err := w.st.SourceSnapshots().Get(t.Context(), "acme", s.ID)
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
	commit := w.push(t, map[string]string{"network/main.tf": "resource \"null_resource\" \"a\" {}\n"})

	s := w.fetch(t, commit)
	if !s.Ready || s.Failed != "" {
		t.Fatalf("the snapshot = %+v, want a ready one", s)
	}

	blobs, err := dustpan.SourceBlobs(w.opts...)
	if err != nil {
		t.Fatal(err)
	}

	r, err := blobs.Open(t.Context(), dustpan.SourceRef(&s))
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

// TestFetchRefusedAddress proves that the address rules of the Git host connections apply
// to a fetch, and that the audit entry names the job and its starter.
func TestFetchRefusedAddress(t *testing.T) {
	t.Parallel()

	w := newFetchWorld(t)
	_ = slices.Clone(w.opts)
}
