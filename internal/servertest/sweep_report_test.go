package servertest_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// createSweepPool makes a runner pool of the sweep purpose and returns its ID.
func createSweepPool(h *rtHarness, name string) string {
	h.t.Helper()

	var pool struct {
		ID string `json:"id"`
	}

	body := encodeJSON(h, map[string]any{"name": name, "purpose": "sweeps"})

	h.decode(h.call(http.MethodPost, "/api/dustpan/v1/namespaces/acme/runner-pools", string(body),
		http.StatusCreated), &pool)

	if pool.ID == "" {
		h.t.Fatalf("the sweep pool %s has no id", name)
	}

	return pool.ID
}

// seedSweepTargetAndScan creates the sweep target aws on the pool name and
// starts a cloud sweep, through the store. It returns the sweep ID.
func seedSweepTargetAndScan(h *rtHarness, poolName string) string {
	h.t.Helper()

	ctx := h.t.Context()
	st := h.cluster.Store(h.t, 0)

	ns, err := st.GetNamespace(ctx, "acme")
	if err != nil {
		h.t.Fatalf("namespace acme: %v", err)
	}

	fence := ns.Fence()
	at, err := st.DatabaseNow(ctx)
	if err != nil {
		h.t.Fatalf("read the clock of the database: %v", err)
	}

	entry := audit.Entry{
		At: at, Namespace: "acme", Subject: "admin", IDPSubject: "", TokenID: "",
		Action: "namespace:manage-sweeps", Object: "namespace:acme", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: fence.FailoverVersion, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}

	target := unmanaged.Target{
		Namespace: "acme", Name: "aws", Pool: poolName,
		Scopes: []unmanaged.TargetScope{
			{Provider: "aws", Scope: "111111111111", Regions: nil},
		},
		Command: []string{"inventory-sweep"}, Every: 24 * time.Hour, Timeout: 0, Enabled: true,
	}

	if err := st.UnmanagedScans().CreateTarget(ctx, target, fence, entry); err != nil {
		h.t.Fatalf("create sweep target: %v", err)
	}

	scan, err := st.UnmanagedScans().StartScan(ctx, unmanaged.Scan{
		CreatedAt: at, EndedAt: time.Time{}, ID: "", Namespace: "acme", Target: "aws",
		Kind: unmanaged.ScanCloud, Status: "", StartedBy: "", Reason: "", Scopes: nil,
		Counts: unmanaged.ScanCounts{},
	}, fence, entry)
	if err != nil {
		h.t.Fatalf("start sweep: %v", err)
	}

	return scan.ID
}

// sweepReportBody returns a valid sweep report for the aws target.
func sweepReportBody() []byte {
	return []byte(
		`{"format":"opendustpan-sweep-report","version":1,` +
			`"scopes":[{"provider":"aws","scope":"111111111111"}]}` + "\n" +
			`{"provider":"aws","id":"arn:aws:s3:::bucket","type":"AWS::S3::Bucket","name":"bucket"}` + "\n",
	)
}

// TestSweepReportPollAndUpload polls a sweep as a runner of a sweep pool and
// uploads its report through the session, which ends the sweep. It is the
// round-trip of the sweep poll and report flow.
func TestSweepReportPollAndUpload(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))

	client := &session.Client{
		Server:    publicURL,
		Transport: httpTransport{h: h},
		Release:   "0.0.1",
		Now:       nil,
		StepUser:  nil,
	}

	poolID := createSweepPool(h, "sweepers")
	// The pool name is the target pool; the ID is the claim kind.
	_ = poolID
	sweepID := seedSweepTargetAndScan(h, "sweepers")
	rn := joinPoolRunner(h, client, poolID, "sweep-builder")

	resp := pollOnce(h, client, rn)
	if resp.Status != http.StatusOK {
		t.Fatalf("poll = %d %s, want 200 with the sweep", resp.Status, resp.Body)
	}

	var work protocol.Work
	h.decode(string(resp.Body), &work)

	if work.Sweep != sweepID || work.Operation == "" {
		t.Fatalf("work = %+v, want the sweep %s", work, sweepID)
	}

	handoffPath := "/runner/v1/claims/" + work.Operation + "/handoff"
	handoffResp := runnerPost(h, client, rn, handoffPath, struct{}{})

	if handoffResp.Status != http.StatusOK {
		t.Fatalf("handoff = %d %s, want 200", handoffResp.Status, handoffResp.Body)
	}

	var handoff protocol.HandoffResponse
	h.decode(string(handoffResp.Body), &handoff)

	if handoff.HandoffToken == "" {
		t.Fatal("handoff has no token")
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate session key: %v", err)
	}

	challenge := runner.SessionChallenge(publicURL, handoff.HandoffToken, runner.Key{Public: pub})
	sessionReq := protocol.SessionRequest{
		HandoffToken: handoff.HandoffToken, PublicKey: pub, Proof: ed25519.Sign(priv, challenge),
		Release: "0.0.1", StepUser: nil,
	}

	rawReq, err := json.Marshal(sessionReq)
	if err != nil {
		t.Fatalf("encode session request: %v", err)
	}

	tokSum := sha256.Sum256([]byte(handoff.HandoffToken))
	subject := hex.EncodeToString(tokSum[:])

	sessResp, err := client.Signed(t.Context(), priv, subject, &session.Request{
		Method: http.MethodPost, Path: protocol.PathSession, Body: rawReq,
		Header: map[string]string{"Content-Type": "application/json"},
	}, nil)
	if err != nil || sessResp.Status != http.StatusOK {
		t.Fatalf("session exchange = %+v, %v, want 200", sessResp, err)
	}

	var sess protocol.SessionResponse
	h.decode(string(sessResp.Body), &sess)

	if sess.Session == "" {
		t.Fatal("session has no id")
	}

	report := sweepReportBody()
	sum := sha256.Sum256(report)

	putResp, err := client.Signed(t.Context(), priv, sess.Session, &session.Request{
		Method: http.MethodPut, Path: protocol.PathSessionSweepReport, Body: report,
		Header: map[string]string{"Content-Type": "application/octet-stream"},
	}, sum[:])
	if err != nil {
		t.Fatalf("upload report: %v", err)
	}

	if putResp.Status != http.StatusNoContent {
		t.Fatalf("upload report = %d %s, want 204", putResp.Status, putResp.Body)
	}

	st := h.cluster.Store(t, 0)
	got, err := st.UnmanagedScans().Scan(t.Context(), namespace.Name("acme"), sweepID)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}

	if got.Status != unmanaged.ScanMatching {
		t.Fatalf("status = %q, want matching", got.Status)
	}
}

// ensureSweepPool creates the sweep pool, its target and a runner once, for
// the round-trip flow. Later runs reuse them.
func (h *rtHarness) ensureSweepPool() {
	h.t.Helper()

	if h.sweepPoolID != "" {
		return
	}

	poolID := createSweepPool(h, "sweepers")

	ctx := h.t.Context()
	st := h.cluster.Store(h.t, 0)

	ns, err := st.GetNamespace(ctx, "acme")
	if err != nil {
		h.t.Fatalf("namespace acme: %v", err)
	}

	fence := ns.Fence()
	at, err := st.DatabaseNow(ctx)
	if err != nil {
		h.t.Fatalf("read the clock of the database: %v", err)
	}

	entry := audit.Entry{
		At: at, Namespace: "acme", Subject: "admin", IDPSubject: "", TokenID: "",
		Action: "namespace:manage-sweeps", Object: "namespace:acme", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: fence.FailoverVersion, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}

	target := unmanaged.Target{
		Namespace: "acme", Name: "aws", Pool: "sweepers",
		Scopes: []unmanaged.TargetScope{
			{Provider: "aws", Scope: "111111111111", Regions: nil},
		},
		Command: []string{"inventory-sweep"}, Every: 24 * time.Hour, Timeout: 0, Enabled: true,
	}

	if err := st.UnmanagedScans().CreateTarget(ctx, target, fence, entry); err != nil {
		h.t.Fatalf("create sweep target: %v", err)
	}

	client := &session.Client{
		Server:    publicURL,
		Transport: httpTransport{h: h},
		Release:   "0.0.1",
		Now:       nil,
		StepUser:  nil,
	}

	rn := joinPoolRunner(h, client, poolID, "sweep-builder")

	h.sweepPoolID = poolID
	h.sweepTarget = "aws"
	h.sweepRunner = rn
}

// startSweepScan starts a cloud sweep on the sweep target of the round-trip
// flow, through the store. It returns the sweep ID.
func (h *rtHarness) startSweepScan() string {
	h.t.Helper()

	ctx := h.t.Context()
	st := h.cluster.Store(h.t, 0)

	ns, err := st.GetNamespace(ctx, "acme")
	if err != nil {
		h.t.Fatalf("namespace acme: %v", err)
	}

	fence := ns.Fence()
	at, err := st.DatabaseNow(ctx)
	if err != nil {
		h.t.Fatalf("read the clock of the database: %v", err)
	}

	entry := audit.Entry{
		At: at, Namespace: "acme", Subject: "admin", IDPSubject: "", TokenID: "",
		Action: "namespace:manage-sweeps", Object: "namespace:acme", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: fence.FailoverVersion, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}

	scan, err := st.UnmanagedScans().StartScan(ctx, unmanaged.Scan{
		CreatedAt: at, EndedAt: time.Time{}, ID: "", Namespace: "acme", Target: h.sweepTarget,
		Kind: unmanaged.ScanCloud, Status: "", StartedBy: "", Reason: "", Scopes: nil,
		Counts: unmanaged.ScanCounts{},
	}, fence, entry)
	if err != nil {
		h.t.Fatalf("start sweep: %v", err)
	}

	return scan.ID
}

// pollAndReportSweep polls the sweep sweepID as the runner of the round-trip
// flow and uploads its report, which ends the sweep.
func (h *rtHarness) pollAndReportSweep(sweepID string) {
	h.t.Helper()

	client := &session.Client{
		Server:    publicURL,
		Transport: httpTransport{h: h},
		Release:   "0.0.1",
		Now:       nil,
		StepUser:  nil,
	}

	rn := h.sweepRunner

	resp := pollOnce(h, client, rn)
	if resp.Status != http.StatusOK {
		h.t.Fatalf("poll = %d %s, want 200 with the sweep", resp.Status, resp.Body)
	}

	var work protocol.Work
	h.decode(string(resp.Body), &work)

	if work.Sweep != sweepID || work.Operation == "" {
		h.t.Fatalf("work = %+v, want the sweep %s", work, sweepID)
	}

	handoffPath := "/runner/v1/claims/" + work.Operation + "/handoff"
	handoffResp := runnerPost(h, client, rn, handoffPath, struct{}{})

	if handoffResp.Status != http.StatusOK {
		h.t.Fatalf("handoff = %d %s, want 200", handoffResp.Status, handoffResp.Body)
	}

	var handoff protocol.HandoffResponse
	h.decode(string(handoffResp.Body), &handoff)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		h.t.Fatalf("generate session key: %v", err)
	}

	challenge := runner.SessionChallenge(publicURL, handoff.HandoffToken, runner.Key{Public: pub})
	sessionReq := protocol.SessionRequest{
		HandoffToken: handoff.HandoffToken, PublicKey: pub, Proof: ed25519.Sign(priv, challenge),
		Release: "0.0.1", StepUser: nil,
	}

	rawReq, err := json.Marshal(sessionReq)
	if err != nil {
		h.t.Fatalf("encode session request: %v", err)
	}

	tokSum := sha256.Sum256([]byte(handoff.HandoffToken))
	subject := hex.EncodeToString(tokSum[:])

	sessResp, err := client.Signed(h.t.Context(), priv, subject, &session.Request{
		Method: http.MethodPost, Path: protocol.PathSession, Body: rawReq,
		Header: map[string]string{"Content-Type": "application/json"},
	}, nil)
	if err != nil || sessResp.Status != http.StatusOK {
		h.t.Fatalf("session exchange = %+v, %v, want 200", sessResp, err)
	}

	var sess protocol.SessionResponse
	h.decode(string(sessResp.Body), &sess)

	report := sweepReportBody()
	sum := sha256.Sum256(report)

	putResp, err := client.Signed(h.t.Context(), priv, sess.Session, &session.Request{
		Method: http.MethodPut, Path: protocol.PathSessionSweepReport, Body: report,
		Header: map[string]string{"Content-Type": "application/octet-stream"},
	}, sum[:])
	if err != nil {
		h.t.Fatalf("upload report: %v", err)
	}

	if putResp.Status != http.StatusNoContent {
		h.t.Fatalf("upload report = %d %s, want 204", putResp.Status, putResp.Body)
	}
}

// Ensure the import of servertest is used when the database is absent.
var _ = servertest.Token
