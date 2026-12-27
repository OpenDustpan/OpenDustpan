package servertest_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	sweepSeedIP    = "192.0.2.1"
	sweepSeedAgent = "servertest-sweep"
	sweepSeedEvery = 24 * time.Hour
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

// sweepSeedEntry returns the fence of the namespace acme, the time of the
// database and the audit entry of the seed writes.
func sweepSeedEntry(h *rtHarness) (namespace.Fence, time.Time, audit.Entry) {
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

	return fence, at, audit.Entry{
		At: at, Namespace: "acme", Subject: "admin", IDPSubject: "", TokenID: "",
		Action: "namespace:manage-sweeps", Object: "namespace:acme", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: sweepSeedIP, UserAgent: sweepSeedAgent,
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: fence.FailoverVersion, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}
}

// createSweepTarget creates the sweep target name on the pool poolName,
// through the store.
func createSweepTarget(h *rtHarness, poolName, name string) {
	h.t.Helper()

	fence, _, entry := sweepSeedEntry(h)

	target := unmanaged.Target{
		Namespace: "acme", Name: name, Pool: poolName,
		Scopes: []unmanaged.TargetScope{
			{Provider: "aws", Scope: "111111111111", Regions: nil},
		},
		Command: []string{"inventory-sweep"}, Every: sweepSeedEvery, Timeout: 0, Enabled: true,
		ID: "",
	}

	err := h.cluster.Store(h.t, 0).UnmanagedScans().CreateTarget(h.t.Context(), target, fence, entry)
	if err != nil {
		h.t.Fatalf("create sweep target: %v", err)
	}
}

// startSweep starts a cloud sweep on the target of acme, through the store. It
// returns the sweep ID.
func startSweep(h *rtHarness, target string) string {
	h.t.Helper()

	fence, at, entry := sweepSeedEntry(h)

	scan, err := h.cluster.Store(h.t, 0).UnmanagedScans().StartScan(h.t.Context(), unmanaged.Scan{
		CreatedAt: at, EndedAt: time.Time{}, ID: "", Namespace: "acme", Target: target,
		Kind: unmanaged.ScanCloud, Status: "", StartedBy: "", Reason: "", Scopes: nil,
		Counts: unmanaged.ScanCounts{
			Records: 0, Managed: 0, Elsewhere: 0, NotInAnyUnit: 0, LeftBehind: 0,
			ManagedTwice: 0, Resolved: 0, Rejected: 0, OutOfScope: 0,
		},
		TargetID: "",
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

	h.ensureSweepPool()

	sweepID := h.startSweepScan()
	h.pollAndReportSweep(sweepID)

	got, err := h.cluster.Store(t, 0).UnmanagedScans().Scan(t.Context(), namespace.Name("acme"), sweepID)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}

	if got.Status != unmanaged.ScanMatching {
		t.Fatalf("status = %q, want matching", got.Status)
	}
}

// sweepSessionClient returns the client of the runner session of the
// round-trip flow.
func sweepSessionClient(h *rtHarness) *session.Client {
	return &session.Client{
		Server:    publicURL,
		Transport: httpTransport{h: h},
		Release:   "0.0.1",
		Now:       nil,
		StepUser:  nil,
	}
}

// ensureSweepPool creates the sweep pool and a runner once, for the round-trip
// flow. Later runs reuse them.
func (h *rtHarness) ensureSweepPool() {
	h.t.Helper()

	if h.sweepPoolID != "" {
		return
	}

	h.sweepPoolID = createSweepPool(h, "sweepers")
	h.sweepRunner = joinPoolRunner(h, sweepSessionClient(h), h.sweepPoolID, "sweep-builder")
}

// startSweepScan makes a new sweep target on the sweep pool of the round-trip
// flow and starts a cloud sweep on it, through the store. Each run makes its
// own target, because a target accepts a new sweep only when the last one is
// over. It returns the sweep ID.
func (h *rtHarness) startSweepScan() string {
	h.t.Helper()

	h.sweepSeq++
	h.sweepTarget = "aws-" + strconv.Itoa(h.sweepSeq)

	createSweepTarget(h, "sweepers", h.sweepTarget)

	return startSweep(h, h.sweepTarget)
}

// claimSweepHandoff polls the sweep sweepID as the runner of the round-trip
// flow and returns the handoff token of its claim.
func (h *rtHarness) claimSweepHandoff(client *session.Client, sweepID string) string {
	h.t.Helper()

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

	if handoff.HandoffToken == "" {
		h.t.Fatal("handoff has no token")
	}

	return handoff.HandoffToken
}

// openSweepSession exchanges the handoff token for a session and returns the
// key and the ID of the session.
func (h *rtHarness) openSweepSession(client *session.Client, handoffToken string) (ed25519.PrivateKey, string) {
	h.t.Helper()

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		h.t.Fatalf("generate session key: %v", err)
	}

	challenge := runner.SessionChallenge(publicURL, handoffToken, runner.Key{Public: pub, CreatedAt: time.Time{}})
	sessionReq := protocol.SessionRequest{
		HandoffToken: handoffToken, PublicKey: pub, Proof: ed25519.Sign(priv, challenge),
		Release: "0.0.1", StepUser: nil,
	}

	rawReq, err := json.Marshal(sessionReq)
	if err != nil {
		h.t.Fatalf("encode session request: %v", err)
	}

	tokSum := sha256.Sum256([]byte(handoffToken))
	subject := hex.EncodeToString(tokSum[:])

	sessResp, err := client.Signed(h.t.Context(), priv, subject, &session.Request{
		Method: http.MethodPost, Path: protocol.PathSession, Body: rawReq,
		Header: map[string]string{"Content-Type": "application/json"}, NewConn: false,
	}, nil)
	if err != nil || sessResp.Status != http.StatusOK {
		h.t.Fatalf("session exchange = %+v, %v, want 200", sessResp, err)
	}

	var sess protocol.SessionResponse
	h.decode(string(sessResp.Body), &sess)

	if sess.Session == "" {
		h.t.Fatal("session has no id")
	}

	return priv, sess.Session
}

// pollAndReportSweep polls the sweep sweepID as the runner of the round-trip
// flow and uploads its report, which ends the sweep.
func (h *rtHarness) pollAndReportSweep(sweepID string) {
	h.t.Helper()

	client := sweepSessionClient(h)
	priv, sessionID := h.openSweepSession(client, h.claimSweepHandoff(client, sweepID))

	report := sweepReportBody()
	sum := sha256.Sum256(report)

	putResp, err := client.Signed(h.t.Context(), priv, sessionID, &session.Request{
		Method: http.MethodPut, Path: protocol.PathSessionSweepReport, Body: report,
		Header: map[string]string{"Content-Type": "application/octet-stream"}, NewConn: false,
	}, sum[:])
	if err != nil {
		h.t.Fatalf("upload report: %v", err)
	}

	if putResp.Status != http.StatusNoContent {
		h.t.Fatalf("upload report = %d %s, want 204", putResp.Status, putResp.Body)
	}
}
