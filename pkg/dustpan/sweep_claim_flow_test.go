package dustpan_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/secret"
)

// flowNow returns the fixed time of the seeded audit entries, and of a server
// that no runner calls.
func flowNow() time.Time {
	return time.Date(2026, time.November, 1, 12, 0, 0, 0, time.UTC)
}

// flowClock returns a clock that reads the time of the store st. A server and a
// runner that share it make proofs that the store accepts for the whole test,
// because the store compares the time of a proof with its own clock. After the
// store closes, the clock stands.
func flowClock(t *testing.T, st *sqlite.Store) func() time.Time {
	t.Helper()

	last, err := st.DatabaseNow(t.Context())
	if err != nil {
		t.Fatalf("read the clock of the store: %v", err)
	}

	ctx := context.WithoutCancel(t.Context())

	var mu sync.Mutex

	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()

		if at, readErr := st.DatabaseNow(ctx); readErr == nil {
			last = at
		}

		return last
	}
}

// sweepFlowServer is a built-in server over SQLite with the runner stores and
// the sweep store, with the namespace acme.
type sweepFlowServer struct {
	server  *dustpan.Server
	handler http.Handler
	store   *sqlite.Store
	now     func() time.Time
}

// newSweepFlowServer builds the server that TestSweepClaimFlow drives.
func newSweepFlowServer(t *testing.T) *sweepFlowServer {
	t.Helper()

	return buildSweepFlowServer(t, withScanStore)
}

// withScanStore gives the server the sweep store of st.
func withScanStore(st *sqlite.Store) []dustpan.Option {
	return []dustpan.Option{dustpan.WithScanStore(st.UnmanagedScans())}
}

// withoutScanStore gives the server no sweep store, so it must build no sweep
// claimer. The test still seeds sweeps through the SQLite store.
func withoutScanStore(*sqlite.Store) []dustpan.Option {
	return nil
}

// buildSweepFlowServer builds the server of the sweep flow tests with the
// options that extra returns for the store.
func buildSweepFlowServer(t *testing.T, extra func(st *sqlite.Store) []dustpan.Option) *sweepFlowServer {
	t.Helper()

	st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	blobs, err := fs.Open(filepath.Join(t.TempDir(), "blobs"))
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := blobs.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.Unix(0, 0), Name: "acme",
		PrimaryInstallation: installationName, FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err = st.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("key wrapper: %v", err)
	}

	authn := tokenMapAuthenticator{tokens: map[string]identity.Principal{
		runnerAdminToken: {
			Subject: "operator", DisplayName: "operator", Admin: true, TokenID: "", TokenExpiresAt: time.Time{},
			TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
		},
	}}

	now := flowClock(t, st)
	opts := append([]dustpan.Option{
		dustpan.WithInstallation(installationName),
		dustpan.WithNamespaceStore(st),
		dustpan.WithStackStore(st),
		dustpan.WithUpdateStore(st),
		dustpan.WithCheckpointStore(st),
		dustpan.WithEventStore(st),
		dustpan.WithSecretKeyStore(st),
		dustpan.WithSecretWrapper(wrapper),
		dustpan.WithWorkspaceStore(st),
		dustpan.WithStateStore(st),
		dustpan.WithBlobStore(blobs),
		dustpan.WithInventoryReader(st),
		dustpan.WithAuthenticator(authn),
		dustpan.WithDurableStore(st.DurableOperations()),
		dustpan.WithJobStore(st.Jobs()),
		dustpan.WithPublicURL("https://dustpan.test/"),
		dustpan.WithRunners(st.Runners()),
		dustpan.WithClock(now),
		dustpan.WithSettings(st.SettingStore(), access.SettingDeclarations(), nil),
	}, extra(st)...)

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	return &sweepFlowServer{server: srv, handler: startedHandler(t, srv), store: st, now: now}
}

// flowRunner is a runner that drives the protocol with its own key pair.
type flowRunner struct {
	tb    testing.TB
	srv   *httptest.Server
	id    string
	pub   ed25519.PublicKey
	priv  ed25519.PrivateKey
	token string
	rel   string
	now   func() time.Time
}

// newFlowRunner starts a test HTTP server for the handler and returns a runner
// with a fresh key pair. Its proofs carry the time of now.
func newFlowRunner(tb testing.TB, h http.Handler, now func() time.Time) *flowRunner {
	tb.Helper()

	srv := httptest.NewServer(h)
	tb.Cleanup(srv.Close)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		tb.Fatalf("generate key: %v", err)
	}

	return &flowRunner{
		tb: tb, srv: srv, id: "", pub: pub, priv: priv,
		token: runner.JoinTokenPrefix + "flow-secret", rel: "0.0.1", now: now,
	}
}

// join registers the runner with the join token and the pool.
func (f *flowRunner) join(pool string) {
	f.tb.Helper()

	req := protocol.JoinRequest{
		Token: f.token, Pool: pool, Name: "linux-1", Kind: string(runner.KindKubernetes),
		Isolation: string(runner.IsolationKubernetes), Labels: map[string]string{}, PublicKey: f.pub,
		Proof: ed25519.Sign(f.priv, runner.JoinChallenge("https://dustpan.test", pool, "linux-1", f.token)),
	}

	status, body := f.raw(http.MethodPost, protocol.PathJoin, req, "0.0.1", "")
	if status != http.StatusOK {
		f.tb.Fatalf("join = %d %s, want 200", status, body)
	}

	var resp protocol.JoinResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		f.tb.Fatalf("decode join: %v", err)
	}

	f.id = resp.Runner
}

// poll long-polls for one sweep and returns it, or nil when the poll answers
// 204.
func (f *flowRunner) poll(waitMillis int64) *protocol.Work {
	f.tb.Helper()

	st := f.stamp()
	req := protocol.PollRequest{Wait: protocol.Duration(waitMillis), AssignmentVersion: 1}
	raw := encodeFlow(f.tb, req)
	sum := sha256.Sum256(raw)
	proof := f.proof(protocol.PathPoll, sum[:], st)

	status, body := f.send(http.MethodPost, protocol.PathPoll, raw, proof, "0.0.1")
	if status == http.StatusNoContent {
		return nil
	}

	if status != http.StatusOK {
		f.tb.Fatalf("poll = %d %s, want 200 or 204", status, body)
	}

	var work protocol.Work
	if err := json.Unmarshal(body, &work); err != nil {
		f.tb.Fatalf("decode work: %v", err)
	}

	return &work
}

// release gives back the claim of the operation.
func (f *flowRunner) release(operation string) {
	f.tb.Helper()

	status, body := f.releaseWith(operation, protocol.ReleaseRequest{Reason: "test", ExitCode: nil, Refusal: ""})
	if status != http.StatusOK && status != http.StatusNoContent {
		f.tb.Fatalf("release = %d %s, want 204", status, body)
	}
}

// handoff asks for the handoff token of the claim of the operation.
func (f *flowRunner) handoff(operation string) string {
	f.tb.Helper()

	st := f.stamp()
	path := opPathFlow(operation, "/handoff")
	raw := encodeFlow(f.tb, struct{}{})
	sum := sha256.Sum256(raw)
	proof := f.proof(path, sum[:], st)

	status, body := f.send(http.MethodPost, path, raw, proof, "0.0.1")
	if status != http.StatusOK {
		f.tb.Fatalf("handoff = %d %s, want 200", status, body)
	}

	var resp protocol.HandoffResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		f.tb.Fatalf("decode handoff: %v", err)
	}

	return resp.HandoffToken
}

// openSession exchanges the handoff token for a launcher session over HTTP
// and returns the session ID and the session key.
func (f *flowRunner) openSession(handoff string) (string, ed25519.PrivateKey) {
	f.tb.Helper()

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		f.tb.Fatalf("generate session key: %v", err)
	}

	// Create the session challenge and sign it with the new session key.
	// The server trims the trailing slash from the public URL, so use it without.
	sessionKey := runner.Key{Public: pub, CreatedAt: f.now()}
	challenge := runner.SessionChallenge("https://dustpan.test", handoff, sessionKey)
	bodyProof := ed25519.Sign(priv, challenge)

	// The proof header subject is the SHA-256 of the handoff token.
	sum := sha256.Sum256([]byte(handoff))
	subject := hex.EncodeToString(sum[:])

	// Marshal the request to JSON - use the same bytes for body and body hash.
	req := protocol.SessionRequest{
		HandoffToken: handoff,
		PublicKey:    pub,
		Proof:        bodyProof,
		Release:      f.rel,
		StepUser:     nil,
	}
	raw, err := json.Marshal(req)
	if err != nil {
		f.tb.Fatalf("marshal session request: %v", err)
	}
	bodySum := sha256.Sum256(raw)

	st := f.stamp()
	proofHeader := f.proofWith(
		http.MethodPost, protocol.PathSession, flowSigner{subject: subject, key: priv}, bodySum[:], st,
	)

	// Send the raw JSON bytes directly, like the existing test does.
	status, body := f.send(http.MethodPost, protocol.PathSession, raw, proofHeader, f.rel)
	if status != http.StatusOK {
		f.tb.Fatalf("session exchange = %d %s, want 200", status, body)
	}

	var resp protocol.SessionResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		f.tb.Fatalf("decode session response: %v", err)
	}

	if resp.AssignmentVersion != 1 {
		f.tb.Fatalf("sweep assignment version = %d, want 1", resp.AssignmentVersion)
	}

	return resp.Session, priv
}

// uploadReport uploads the report to the sweep-report route with the session
// key.
func (f *flowRunner) uploadReport(session string, key ed25519.PrivateKey, report []byte) (int, []byte) {
	f.tb.Helper()

	sum := sha256.Sum256(report)
	st := f.stamp()
	proof := f.proofWith(
		http.MethodPut,
		protocol.PathSessionSweepReport,
		flowSigner{subject: session, key: key},
		sum[:],
		st,
	)
	proofHeader := proof
	contentHash := hex.EncodeToString(sum[:])

	req, err := http.NewRequestWithContext(f.tb.Context(), http.MethodPut,
		f.srv.URL+protocol.PathSessionSweepReport, bytes.NewReader(report))
	if err != nil {
		f.tb.Fatalf("request: %v", err)
	}

	req.Header.Set(protocol.HeaderRelease, "0.0.1")
	req.Header.Set(protocol.HeaderProof, proofHeader)
	req.Header.Set(protocol.HeaderContentSHA256, contentHash)

	rec := httptest.NewRecorder()
	f.srv.Config.Handler.ServeHTTP(rec, req)

	return rec.Code, rec.Body.Bytes()
}

// stamp is the nonce and the time of a proof.
type flowStamp struct {
	nonce string
	at    time.Time
}

// stamp returns a fresh stamp.
func (f *flowRunner) stamp() flowStamp {
	f.tb.Helper()

	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		f.tb.Fatalf("nonce: %v", err)
	}

	return flowStamp{nonce: hex.EncodeToString(b), at: f.now()}
}

// proof returns the proof header of a POST for the runner key.
func (f *flowRunner) proof(path string, bodySum []byte, st flowStamp) string {
	f.tb.Helper()

	return f.proofWith(http.MethodPost, path, flowSigner{subject: f.id, key: f.priv}, bodySum, st)
}

// flowSigner is the subject of a proof and the key that signs it.
type flowSigner struct {
	subject string
	key     ed25519.PrivateKey
}

// proofWith returns the proof header signed by the key of the signer.
func (f *flowRunner) proofWith(method, path string, signer flowSigner, bodySum []byte, st flowStamp) string {
	f.tb.Helper()

	p := runner.Proof{Subject: signer.subject, At: st.at, Nonce: st.nonce, Signature: nil}
	p.Signature = ed25519.Sign(signer.key, runner.ProofInput(p, runner.Signed{
		Method: method, PathQuery: path, BodySHA256: bodySum,
	}))

	return fmt.Sprintf("v1 sub=%s t=%d n=%s sig=%s", signer.subject, st.at.UnixMilli(), st.nonce,
		base64.RawURLEncoding.EncodeToString(p.Signature))
}

// raw sends a request with no proof header.
func (f *flowRunner) raw(method, path string, body any, release, proof string) (int, []byte) {
	f.tb.Helper()

	return f.send(method, path, encodeFlow(f.tb, body), proof, release)
}

// send sends a request with the proof and the release.
func (f *flowRunner) send(method, path string, raw []byte, proof, release string) (int, []byte) {
	f.tb.Helper()

	req, err := http.NewRequestWithContext(f.tb.Context(), method, f.srv.URL+path, bytes.NewReader(raw))
	if err != nil {
		f.tb.Fatalf("request: %v", err)
	}

	if release != "" {
		req.Header.Set(protocol.HeaderRelease, release)
	}

	if proof != "" {
		req.Header.Set(protocol.HeaderProof, proof)
	}

	rec := httptest.NewRecorder()
	f.srv.Config.Handler.ServeHTTP(rec, req)

	return rec.Code, rec.Body.Bytes()
}

// encodeFlow marshals body to JSON.
func encodeFlow(tb testing.TB, body any) []byte {
	tb.Helper()

	raw, err := json.Marshal(body)
	if err != nil {
		tb.Fatalf("encode body: %v", err)
	}

	return raw
}

// opPathFlow returns the path of the operation with the suffix.
func opPathFlow(operation, suffix string) string {
	return protocol.Prefix + "/claims/" + operation + suffix
}

// seedSweepPool creates a sweep pool and a join token in acme, and returns the
// pool ID.
func seedSweepPool(t *testing.T, st *sqlite.Store) string {
	t.Helper()

	ctx := t.Context()
	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	now := flowClock(t, st)()
	entry := flowEntry("namespace:manage-runners")

	pool, err := st.Runners().CreatePool(ctx, runner.Pool{
		PodCheck: "",
		ID:       "", Namespace: "acme", Name: "sweepers", Purpose: runner.PurposeSweeps, Lease: runner.DefaultLease,
		Concurrency: 2, Isolation: []runner.Isolation{runner.IsolationKubernetes},
		GitCredentials: runner.GitCredentials{Mode: runner.GitCredentialsForge, Helper: ""},
		CreatedAt:      now, UpdatedAt: now,
	}, fence, []audit.Entry{entry})
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}

	sum := sha256.Sum256([]byte(runner.JoinTokenPrefix + "flow-secret"))
	joinToken := runner.JoinToken{
		ID: "", Pool: pool.ID, SHA256: hex.EncodeToString(sum[:]), CreatedBy: "operator", CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsedAt: time.Time{}, UsedBy: "", RevokedAt: time.Time{},
	}

	_, err = st.Runners().CreateJoinToken(ctx, joinToken, fence, []audit.Entry{entry})
	if err != nil {
		t.Fatalf("create join token: %v", err)
	}

	return pool.ID
}

// flowEntry is the audit entry of a seed step in acme.
func flowEntry(action string) audit.Entry {
	return audit.Entry{
		At: flowNow(), Namespace: "acme", Subject: "operator", IDPSubject: "", TokenID: "",
		Action: action, Object: "namespace:acme", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}
}

// seedSweep makes a sweep target on the pool sweepers and starts a cloud sweep.
func seedSweep(t *testing.T, st *sqlite.Store) unmanaged.Scan {
	t.Helper()

	ctx := t.Context()
	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	entry := flowEntry("namespace:manage-sweeps")

	target := unmanaged.Target{
		Namespace: "acme", Name: "aws", Pool: "sweepers",
		Scopes: []unmanaged.TargetScope{
			{Provider: "aws", Scope: "111111111111", Regions: nil},
		},
		Command: []string{"inventory-sweep"}, Every: 24 * time.Hour, Timeout: 0, Enabled: true,
		ID: "",
	}

	err := st.UnmanagedScans().CreateTarget(ctx, target, fence, entry)
	if err != nil {
		t.Fatalf("create target: %v", err)
	}

	scan, err := st.UnmanagedScans().StartScan(ctx, unmanaged.Scan{
		CreatedAt: flowClock(t, st)(), EndedAt: time.Time{}, ID: "", Namespace: "acme", Target: "aws",
		Kind: unmanaged.ScanCloud, Status: "", StartedBy: "", Reason: "", Scopes: nil,
		Counts: unmanaged.ScanCounts{
			Records: 0, Managed: 0, Elsewhere: 0, NotInAnyUnit: 0, LeftBehind: 0, ManagedTwice: 0,
			Resolved: 0, Rejected: 0, OutOfScope: 0,
		},
		TargetID: "",
	}, fence, entry)
	if err != nil {
		t.Fatalf("start scan: %v", err)
	}

	return scan
}

// TestSweepClaimFlow drives the full sweep flow over the real HTTP handler
// stack: a runner joins a sweep pool, polls and gets the sweep, releases it,
// then a launcher opens a session and uploads the report, which ends the sweep.
func TestSweepClaimFlow(t *testing.T) {
	t.Parallel()

	s := newSweepFlowServer(t)
	pool := seedSweepPool(t, s.store)
	scan := seedSweep(t, s.store)

	runnerClient := newFlowRunner(t, s.handler, s.now)
	runnerClient.join(pool)

	// The poll claims the sweep and moves it to running.
	work := runnerClient.poll(2000)
	if work == nil {
		t.Fatal("poll got no work, want the sweep")
	}

	if work.Sweep != scan.ID {
		t.Fatalf("work sweep = %q, want %q", work.Sweep, scan.ID)
	}

	requireSweepStatus(t, s, scan.ID, unmanaged.ScanRunning)

	// A release moves the sweep back to dispatched.
	runnerClient.release(work.Operation)
	requireSweepStatus(t, s, scan.ID, unmanaged.ScanDispatched)

	// The runner claims again, then a launcher opens a session and uploads the
	// report, which ends the sweep.
	work = runnerClient.poll(2000)
	if work == nil {
		t.Fatal("second poll got no work, want the sweep")
	}

	handoff := runnerClient.handoff(work.Operation)

	session, key := runnerClient.openSession(handoff)

	status, body := runnerClient.uploadReport(session, key, flowReport())
	if status != http.StatusNoContent {
		t.Fatalf("upload report = %d %s, want 204", status, body)
	}

	requireSweepStatus(t, s, scan.ID, unmanaged.ScanMatching)

	reportKey, err := s.store.UnmanagedScans().ScanReportKey(t.Context(), "acme", scan.ID)
	if err != nil {
		t.Fatalf("report key: %v", err)
	}

	if reportKey == "" {
		t.Fatal("report key is empty, want the stored key")
	}
}

// releaseWith sends a release of the claim of operation with req, and returns
// the status and the body of the answer.
func (f *flowRunner) releaseWith(operation string, req protocol.ReleaseRequest) (int, []byte) {
	f.tb.Helper()

	st := f.stamp()
	raw := encodeFlow(f.tb, req)
	sum := sha256.Sum256(raw)
	proof := f.proof(opPathFlow(operation, "/release"), sum[:], st)

	return f.send(http.MethodPost, opPathFlow(operation, "/release"), raw, proof, "0.0.1")
}

// TestSweepClaimRefusesARefusalReason proves that a sweep claim has no step
// user and no launcher exit: a release with either reason gets 400 and leaves
// the sweep running, and a plain release still moves it back to dispatched.
func TestSweepClaimRefusesARefusalReason(t *testing.T) {
	t.Parallel()

	s := newSweepFlowServer(t)
	pool := seedSweepPool(t, s.store)
	scan := seedSweep(t, s.store)

	runnerClient := newFlowRunner(t, s.handler, s.now)
	runnerClient.join(pool)

	work := runnerClient.poll(2000)
	if work == nil {
		t.Fatal("poll got no work, want the sweep")
	}

	exit := 67
	for _, req := range []protocol.ReleaseRequest{
		{Reason: protocol.ReleaseReasonStepUserRefused, ExitCode: nil, Refusal: ""},
		{Reason: protocol.ReleaseReasonLauncherExit, ExitCode: &exit, Refusal: ""},
		{Reason: protocol.ReleaseReasonImagePullFailed, ExitCode: nil, Refusal: ""},
		{Reason: protocol.ReleaseReasonSandboxStartFailed, ExitCode: nil, Refusal: ""},
		{Reason: protocol.ReleaseReasonWorkRefused, ExitCode: nil, Refusal: ""},
	} {
		if status, body := runnerClient.releaseWith(work.Operation, req); status != http.StatusBadRequest {
			t.Fatalf("release with %s = %d %s, want 400", req.Reason, status, body)
		}

		requireSweepStatus(t, s, scan.ID, unmanaged.ScanRunning)
	}

	runnerClient.release(work.Operation)
	requireSweepStatus(t, s, scan.ID, unmanaged.ScanDispatched)
}

// TestSweepClaimFlowWithoutScanStore proves that a server with no sweep store
// builds no sweep claimer: a poll of a runner of a sweep pool finds no work
// and leaves the sweep as it was, and the report of a live sweep claim is
// refused with 404 and stores no report.
func TestSweepClaimFlowWithoutScanStore(t *testing.T) {
	t.Parallel()

	s := buildSweepFlowServer(t, withoutScanStore)
	pool := seedSweepPool(t, s.store)
	scan := seedSweep(t, s.store)

	runnerClient := newFlowRunner(t, s.handler, s.now)
	runnerClient.join(pool)

	if work := runnerClient.poll(100); work != nil {
		t.Fatalf("poll got work %+v from a server with no sweep store, want 204", work)
	}

	requireSweepStatus(t, s, scan.ID, scan.Status)

	// The sweep claim goes through the runner store, as the claimer would, so
	// that the launcher has a live claim and a session for the report route.
	op, err := s.store.Runners().ClaimSweep(t.Context(), pool, durable.ClaimRequest{
		Owner: runnerClient.id, Kinds: []durable.Kind{runner.SweepKind(pool)}, MaxVersions: nil,
		Lease: runner.DefaultLease, TakeCanceled: false,
	}, namespace.Fence{Namespace: "acme", FailoverVersion: 1})
	if err != nil {
		t.Fatalf("claim sweep: %v", err)
	}

	if err = s.store.Runners().RecordClaim(t.Context(), op.Claim, "", 0); err != nil {
		t.Fatalf("record claim: %v", err)
	}

	handoff := runnerClient.handoff(string(op.Claim.Operation))
	session, key := runnerClient.openSession(handoff)

	status, body := runnerClient.uploadReport(session, key, flowReport())
	if status != http.StatusNotFound {
		t.Fatalf("upload report = %d %s, want 404", status, body)
	}

	const want = "the server has no scan store; start it with --database set to a SQLite or PostgreSQL database"
	if !strings.Contains(string(body), `"not-found"`) || !strings.Contains(string(body), want) {
		t.Fatalf("upload report body = %s, want code not-found and the message %q", body, want)
	}

	reportKey, err := s.store.UnmanagedScans().ScanReportKey(t.Context(), "acme", scan.ID)
	if err != nil {
		t.Fatalf("report key: %v", err)
	}

	if reportKey != "" {
		t.Fatalf("report key = %q after a refused report, want none", reportKey)
	}
}

// flowReport returns a valid sweep report: a header with the account scope and
// one record.
func flowReport() []byte {
	return []byte(
		`{"format":"opendustpan-sweep-report","version":1,` +
			`"scopes":[{"provider":"aws","scope":"111111111111"}]}` + "\n" +
			`{"provider":"aws","id":"arn:aws:s3:::bucket","type":"AWS::S3::Bucket","name":"bucket"}` + "\n",
	)
}

// requireSweepStatus fails the test when the sweep in acme has another status.
func requireSweepStatus(t *testing.T, s *sweepFlowServer, id string, want unmanaged.ScanStatus) {
	t.Helper()

	got, err := s.store.UnmanagedScans().Scan(t.Context(), "acme", id)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}

	if got.Status != want {
		t.Fatalf("status = %q, want %q", got.Status, want)
	}
}
