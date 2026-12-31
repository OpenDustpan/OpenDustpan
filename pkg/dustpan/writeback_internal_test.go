//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package dustpan

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e/githubfake"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

const (
	abandonToken = "admin-token-for-write-back-test-0123456789"
	abandonRepo  = "acme-org/infra"
	abandonFile  = "net.auto.tfvars.json"
	abandonWait  = 30 * time.Second
)

// abandonWorld is a wired server with a namespace, a unit and a connection to a
// fake Git host. forges is a second Git host service over the same stores and
// keys: it stands for the executor that made the commit.
type abandonWorld struct {
	cfg    *settings
	srv    *Server
	fake   *githubfake.Fake
	forges *forge.Service
	url    string
	// key is the Idempotency-Key of each request, or empty for no header.
	key   string
	fence namespace.Fence
	unit  identity.Object
	conn  string
	// committed, when it is set, runs in deliver after the commit and before the
	// server records it.
	committed func()
	// beforeRecord runs between the open of the review request and its record.
	beforeRecord func()
}

// abandonEntry returns an audit entry of the test for object.
func abandonEntry(ns namespace.Name, action, object string) audit.Entry {
	e := profilePurgeEntry()
	e.At = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e.Namespace, e.Subject, e.Action, e.Object = ns, "al", action, object
	e.PrincipalKind = audit.PrincipalKindPerson

	return e
}

// newAbandonWorld starts a server with no write-back executor: the test claims
// the phases itself.
func newAbandonWorld(t *testing.T) *abandonWorld {
	t.Helper()

	return newWriteBackWorld(t, func(srv *Server) { srv.writeBackExecutor = nil })
}

// newWriteBackWorld starts the server over a new SQLite database, after the
// changes of set. The options opts come last.
func newWriteBackWorld(t *testing.T, set func(srv *Server), opts ...Option) *abandonWorld {
	t.Helper()

	var w abandonWorld

	gh := githubfake.New(t, githubConfig())
	w.fake = gh

	if _, err := gh.AddRepo(abandonRepo, map[string][]byte{abandonFile: []byte("{\"size\": 1}\n")}); err != nil {
		t.Fatalf("add the repository: %v", err)
	}

	blobs, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := blobs.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("key wrapper: %v", err)
	}

	authn, err := identity.NewStaticToken("admin", abandonToken)
	if err != nil {
		t.Fatalf("authenticator: %v", err)
	}

	st := openSQLiteForJobTokens(t)
	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close the store: %v", closeErr)
		}
	})

	srv, err := NewServer(append([]Option{
		WithInstallation("test"), WithBuiltinStore(st), WithBlobStore(blobs),
		WithSettings(st.SettingStore(), access.SettingDeclarations(), nil),
		WithAuthenticator(authn), WithSecretWrapper(wrapper), WithGitHostLoopbackForTests(),
		WithGitHostRootCAs(gh.CertPool()), WithLogger(slog.New(slog.DiscardHandler)),
		func(o *settings) { w.cfg = o },
	}, opts...)...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	set(srv)

	w.srv = srv
	w.serve(t, srv)
	w.request(t, http.MethodPost, "/api/server/namespaces", `{"name":"acme"}`, http.StatusCreated)
	w.connect(t)

	return &w
}

// githubConfig lets the installation of the fake write commits, review requests
// and comments.
func githubConfig() githubfake.Config {
	var c githubfake.Config

	c.Permissions = map[string]string{
		"contents": "write", "metadata": "read", "pull_requests": "write", "issues": "write",
	}
	c.Now = time.Now

	return c
}

// serve starts srv with its background work.
func (w *abandonWorld) serve(t *testing.T, srv *Server) {
	t.Helper()

	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("start the server: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())

	var sweeps sync.WaitGroup

	if err := srv.startBackground(ctx, &sweeps); err != nil {
		t.Fatalf("start the background work: %v", err)
	}

	t.Cleanup(sweeps.Wait)
	t.Cleanup(cancel)

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	w.url = ts.URL
}

// request sends a request as the administrator and returns the body.
func (w *abandonWorld) request(t *testing.T, method, path, body string, want int) []byte {
	t.Helper()

	status, _, got := w.exchange(t.Context(), t, method, path, body)
	if status != want {
		t.Fatalf("%s %s = %d %s, want %d", method, path, status, got, want)
	}
	return got
}

// exchange reads one response so the restore poll can check the retry header.
func (w *abandonWorld) exchange(
	ctx context.Context,
	t *testing.T,
	method, path, body string,
) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, w.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	req.Header.Set("Authorization", "Bearer "+abandonToken)
	req.Header.Set("Content-Type", "application/json")

	if w.key != "" {
		req.Header.Set("Idempotency-Key", w.key)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}

	got, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); err != nil || closeErr != nil {
		t.Fatalf("read the answer: %v, %v", err, closeErr)
	}

	return resp.StatusCode, resp.Header, got
}

// connect registers the app, and makes the connection and the unit.
func (w *abandonWorld) connect(t *testing.T) {
	t.Helper()

	ctx := t.Context()

	ns, err := w.cfg.namespaceStore.GetNamespace(ctx, "acme")
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}

	names, err := namespace.NewService(namespace.Config{Store: w.cfg.namespaceStore, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	w.fence = ns.Fence()

	forges, err := newGitHostService(w.cfg, names, w.cfg.observed)
	if err != nil || forges == nil {
		t.Fatalf("Git host service: %v, %v", forges, err)
	}

	w.forges = forges

	e := abandonEntry("", "test", "@server")

	_, err = forges.PutRegistration(ctx, e, forge.KindGitHub, forge.RegistrationInput{
		AppID: w.fake.AppID(), BaseURL: w.fake.URL(), PrivateKey: []byte(w.fake.PrivateKeyPEM()),
		EventSecret: []byte(eventSecret()),
	}, 0)
	if err != nil {
		t.Fatalf("register the app: %v", err)
	}

	if _, err = forges.AssignInstallation(ctx, e, githubfake.DefaultInstallationID, "acme", 0); err != nil {
		t.Fatalf("assign the installation: %v", err)
	}

	conn, err := forges.CreateConnection(ctx, abandonEntry("acme", "test", "acme"), "acme", forge.ConnectionInput{
		Kind: forge.KindGitHub, Auth: forge.AuthApp, InstallationID: githubfake.DefaultInstallationID, Push: true,
	})
	if err != nil {
		t.Fatalf("create the connection: %v", err)
	}

	w.conn = conn.Record.ID

	st, ok := w.cfg.namespaceStore.(checkerStore)
	if !ok {
		t.Fatal("the store keeps no units")
	}

	bare := seedUnit(t, st, ns, "opentofu", "net")

	units, err := w.cfg.inventoryReader.ListUnits(ctx, "acme")
	if err != nil || len(units) != 1 {
		t.Fatalf("list the units: %+v, %v", units, err)
	}

	w.unit = bare.WithUnitID(units[0].UnitID)
}

// deliver runs the deliver phase of a new write-back job as its executor does,
// and returns the ID of the job and its branch. The job then waits for a state
// version.
func (w *abandonWorld) deliver(t *testing.T) (job.ID, string) {
	t.Helper()

	ctx := t.Context()

	host, err := w.forges.Open(ctx, abandonEntry("acme", "test", "acme"), "acme", w.conn)
	if err != nil {
		t.Fatalf("open the connection: %v", err)
	}

	base, err := host.Head(ctx, abandonRepo, "main")
	if err != nil {
		t.Fatalf("read main: %v", err)
	}

	claim := w.claim(t, base.ID)
	branch := "dustpan/" + string(claim.Job)

	var req forge.CommitRequest

	req.Branch, req.NewBranch, req.Base = branch, true, base.ID
	req.Trailer = job.TrailerJob + ": " + string(claim.Job)
	req.Message = "Set size\n\n" + req.Trailer
	req.Changes = []forge.FileChange{{Path: abandonFile, Content: []byte("{\"size\": 2}\n"), Delete: false}}

	records, ok := w.cfg.jobStore.(job.RecordStore)
	if !ok {
		t.Fatal("the job store records no phase")
	}

	intent := job.DeliveryIntent{Branch: branch, Changes: forge.DeliveryOf(req).Changes}
	if err = records.BeginCommit(ctx, claim, intent); err != nil {
		t.Fatalf("begin the commit: %v", err)
	}

	commit, err := host.Commit(ctx, abandonRepo, req)
	if err != nil {
		t.Fatalf("commit: %v", err)
	}

	if w.committed != nil {
		w.committed()
	}

	review, err := host.OpenReview(ctx, abandonRepo, forge.ReviewRequest{
		Branch: branch, Target: "main", Title: "Set size", Body: "A test.",
	})
	if err != nil {
		t.Fatalf("open the review request: %v", err)
	}

	if w.beforeRecord != nil {
		w.beforeRecord()
	}

	err = records.Delivered(ctx, claim, job.DeliveryResult{
		Delivery: job.DeliveryReviewRequest, Commit: commit.ID, Branch: branch, ReviewRequest: review.URL,
		MergedAt: time.Time{}, DeliveredAt: commit.Time,
	}, abandonEntry("acme", "job:deliver", w.unit.String()))
	if err != nil {
		t.Fatalf("record the delivery: %v", err)
	}

	success := job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil}
	if err = w.cfg.jobClaimer(noGates{}).Finish(ctx, claim, success); err != nil {
		t.Fatalf("finish the phase: %v", err)
	}

	return claim.Job, branch
}

// claim stores a write-back job at the commit base and claims its phase.
func (w *abandonWorld) claim(t *testing.T, base string) job.PhaseClaim {
	t.Helper()

	var (
		j     job.Job
		phase job.Phase
	)

	phase.Kind = job.PhaseDeliver
	j.ID, j.State, j.Phases = "job-abandon-1", job.StateQueued, []job.Phase{phase}
	j.StartedBy, j.Source, j.Verification = "al", job.SourceAPI, job.VerificationNone
	j.Spec.Unit, j.Spec.Operation, j.Spec.Executor = w.unit, job.OperationApply, job.ExecutorWriteBack
	j.Spec.Delivery, j.Spec.LocationSource = job.DeliveryReviewRequest, job.LocationSourceUnit
	j.Spec.Location = job.Location{
		Connection: w.conn, Repository: abandonRepo, Ref: "main", Directory: "", Revision: base,
	}
	j.Spec.Edits = []job.FileEdit{{Path: abandonFile, Keys: map[string][]byte{"size": []byte("2")}}}

	_, _, err := w.cfg.jobStore.Create(t.Context(), j, &durable.StartRequest{
		Key: job.PhaseKey(j.ID, 0), Kind: job.KindWriteBack, Version: 1, Input: nil,
	}, w.fence, []audit.Entry{abandonEntry("acme", "job:start", w.unit.String())})
	if err != nil {
		t.Fatalf("create the job: %v", err)
	}

	a, err := w.cfg.jobClaimer(noGates{}).Claim(t.Context(), job.ClaimRequest{
		Owner: "instance-a", Kinds: []durable.Kind{job.KindWriteBack}, MaxVersions: nil, Lease: time.Minute,
		Labels: nil,
	})
	if err != nil {
		t.Fatalf("claim the job: %v", err)
	}

	return a.Claim
}

// noGates is the gate guard of a server with no gate.
type noGates struct{}

func (noGates) Enforced(context.Context, identity.Object) ([]job.EnforcedGate, error) {
	return nil, nil
}

func (noGates) MissingParts() error { return nil }

// abandonAnswer is the part of a job answer that the test reads.
type abandonAnswer struct {
	State   string          `json:"state"`
	Cleanup *abandonCleanup `json:"cleanup"`
}

type abandonCleanup struct {
	State  string `json:"state"`
	Branch string `json:"branch"`
	Reason string `json:"reason"`
}

type abandonGrant struct {
	ID   string `json:"id"`
	Role string `json:"role"`
}

// cleaned reads the job until its cleanup has the state want.
func (w *abandonWorld) cleaned(t *testing.T, id job.ID, want job.CleanupState) abandonAnswer {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), abandonWait)
	defer cancel()

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	for {
		var got abandonAnswer

		body := w.request(t, http.MethodGet, "/api/dustpan/v1/namespaces/acme/jobs/"+string(id), "", http.StatusOK)
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("decode the job: %v", err)
		}

		if got.Cleanup != nil && got.Cleanup.State == string(want) {
			return got
		}

		select {
		case <-ctx.Done():
			t.Fatalf("the job has no cleanup %q: %s", want, body)
		case <-tick.C:
		}
	}
}

// TestAbandonThroughTheServer cancels a job that waits for a state version. The
// server then closes the review request with a comment and deletes the branch,
// and the job and the audit log say so.
func TestAbandonThroughTheServer(t *testing.T) {
	t.Parallel()

	w := newAbandonWorld(t)
	id, branch := w.deliver(t)

	w.request(t, http.MethodPost, "/api/dustpan/v1/namespaces/acme/jobs/"+string(id)+"/cancel", "{}", http.StatusOK)

	got := w.cleaned(t, id, job.CleanupDeleted)
	if got.State != "canceled" || got.Cleanup.Branch != branch || got.Cleanup.Reason != "" {
		t.Fatalf("job = %+v, %+v", got, got.Cleanup)
	}

	if _, err := w.fake.Head(abandonRepo, branch); err == nil {
		t.Error("the branch still exists")
	}

	comments, err := w.fake.Comments(abandonRepo, 1)
	if err != nil || len(comments) != 1 || !strings.Contains(comments[0].Body, string(id)) {
		t.Errorf("comments = %+v, %v; want one that names the job", comments, err)
	}

	log := string(w.request(t, http.MethodGet, "/api/audit/entries?organization=acme", "", http.StatusOK))
	for _, want := range []string{"housekeeping:write-back-cleanup", "job:clean-up", branch} {
		if !strings.Contains(log, want) {
			t.Errorf("the audit log has no %q", want)
		}
	}
}

// TestAbandonKeepsTheBranchOfAPerson pushes a commit to the branch before the
// cancel: the server closes the review request and keeps the branch.
func TestAbandonKeepsTheBranchOfAPerson(t *testing.T) {
	t.Parallel()

	w := newAbandonWorld(t)
	id, branch := w.deliver(t)

	pushed, err := w.fake.Push(abandonRepo, branch, map[string][]byte{"mine.txt": []byte("mine\n")}, "Mine")
	if err != nil {
		t.Fatalf("push: %v", err)
	}

	w.request(t, http.MethodPost, "/api/dustpan/v1/namespaces/acme/jobs/"+string(id)+"/cancel", "{}", http.StatusOK)

	if got := w.cleaned(t, id, job.CleanupKept); !strings.Contains(got.Cleanup.Reason, "a person pushed") {
		t.Fatalf("reason = %q", got.Cleanup.Reason)
	}

	if head, err := w.fake.Head(abandonRepo, branch); err != nil || head.ID != pushed.ID {
		t.Fatalf("head = %+v, %v; want the commit of the person", head, err)
	}
}

// TestAbandonWaitsInMaintenance runs a look while the installation takes no
// writes: the Git host gets no call, because the server cannot record a change.
func TestAbandonWaitsInMaintenance(t *testing.T) {
	t.Parallel()

	w := newAbandonWorld(t)
	id, _ := w.deliver(t)

	w.request(t, http.MethodPost, "/api/dustpan/v1/namespaces/acme/jobs/"+string(id)+"/cancel", "{}", http.StatusOK)
	w.cleaned(t, id, job.CleanupDeleted)

	state, ok := w.cfg.namespaceStore.(maintenance.Store)
	if !ok {
		t.Fatal("the store keeps no installation state")
	}

	ended, err := w.cfg.jobStore.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}

	look := func() (int, error) {
		var sc durable.StepContext

		sc.Operation.Key = job.AbandonKey(id, ended.StateChangedAt)

		w.fake.ResetRequests()

		_, lookErr := w.srv.writeBackCleaner.Kind().Steps[0].Run(t.Context(), sc)

		return w.fake.Calls(), lookErr
	}

	if err := state.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatal(err)
	}

	if calls, err := look(); calls != 0 || !errors.Is(err, maintenance.ErrInMaintenance) {
		t.Fatalf("a look in maintenance = %d calls, %v; want none and ErrInMaintenance", calls, err)
	}

	if err := state.SetState(t.Context(), maintenance.StateNormal); err != nil {
		t.Fatal(err)
	}

	if calls, err := look(); calls == 0 || err != nil {
		t.Fatalf("a look after maintenance = %d calls, %v; want calls", calls, err)
	}
}

// TestAbandonNeedsItsGrant revokes the grant of the cleanup: the server keeps
// the branch and the review request, and the job says why.
func TestAbandonNeedsItsGrant(t *testing.T) {
	t.Parallel()

	w := newAbandonWorld(t)
	id, branch := w.deliver(t)

	w.revokeCleanup(t)
	w.request(t, http.MethodPost, "/api/dustpan/v1/namespaces/acme/jobs/"+string(id)+"/cancel", "{}", http.StatusOK)

	if got := w.cleaned(t, id, job.CleanupKept); !strings.Contains(got.Cleanup.Reason, "may not job:clean-up") {
		t.Fatalf("reason = %q", got.Cleanup.Reason)
	}

	if _, err := w.fake.Head(abandonRepo, branch); err != nil {
		t.Fatalf("the branch is gone: %v", err)
	}
}

// revokeCleanup revokes the grant of the cleanup in the namespace.
func (w *abandonWorld) revokeCleanup(t *testing.T) {
	t.Helper()

	var grants struct {
		Grants []abandonGrant `json:"grants"`
	}

	body := w.request(t, http.MethodGet, "/api/server/namespaces/acme/grants", "", http.StatusOK)
	if err := json.Unmarshal(body, &grants); err != nil {
		t.Fatalf("decode the grants: %v", err)
	}

	revoked := 0

	for _, g := range grants.Grants {
		if g.Role == "housekeeping-write-back-cleanup" {
			w.request(t, http.MethodDelete, "/api/server/namespaces/acme/grants/"+g.ID, "", http.StatusNoContent)

			revoked++
		}
	}

	if revoked != 1 {
		t.Fatalf("the namespace has %d grants of the cleanup, want 1: %s", revoked, body)
	}
}

// eventSecret returns the event secret of the app.
func eventSecret() string { return strings.Repeat("0123456789abcdef", 2) }
