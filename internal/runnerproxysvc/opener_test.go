package runnerproxysvc_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/secret"
)

// openerAdminToken is the bootstrap token of the server of the opener tests.
const openerAdminToken = "opener-admin-token-0123456789abcdef0123456789"

// openerPublicURL is the URL that the server of the tests knows itself by,
// and that the challenges of the protocol sign. The transport of the client
// sends to the address of the test server.
const openerPublicURL = "https://dustpan.opener.test"

// openerRelease is the release that the client of the tests sends. The server
// of the tests is a development build, which accepts the releases 0.0.x.
const openerRelease = "0.0.1"

// openerUpstream is the upstream proxy of the pools of the tests, and
// openerUpstreamUser and openerUpstreamPassword its credential.
const (
	openerUpstream         = "http://upstream.opener.test:3128"
	openerUpstreamUser     = "upstream-user"
	openerUpstreamPassword = "upstream-password-0123456789abcdef"
)

// errTransportDown is the answer of a transport that got no response, as a
// server that is down gives.
var errTransportDown = errors.New("the server is down QZ7-transport-text")

// openerTransport sends the requests of the runner protocol to the test
// server.
type openerTransport struct {
	base   string
	client *http.Client
}

// Do implements session.Transport.
func (t openerTransport) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	hr, err := http.NewRequestWithContext(ctx, req.Method, t.base+req.Path, bytes.NewReader(req.Body))
	if err != nil {
		return nil, fmt.Errorf("build %s %s: %w", req.Method, req.Path, err)
	}

	for k, v := range req.Header {
		hr.Header.Set(k, v)
	}

	resp, err := t.client.Do(hr)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", req.Method, req.Path, err)
	}

	body, readErr := io.ReadAll(resp.Body)
	if err = errors.Join(readErr, resp.Body.Close()); err != nil {
		return nil, fmt.Errorf("read %s %s: %w", req.Method, req.Path, err)
	}

	return &session.Response{Status: resp.StatusCode, Body: body, RetryAfter: 0}, nil
}

// openerRunner is a runner that joined a pool: its key and its ID.
type openerRunner struct {
	key ed25519.PrivateKey
	id  string
}

// openerClaim is one claimed phase: its operation, the runner that holds it,
// and the handoff token of its launcher.
type openerClaim struct {
	operation string
	runner    openerRunner
	handoff   string
}

// openerEnv is a real server on the built-in SQLite store, with one
// namespace, one workspace, one pool with proxy settings and one runner with
// a live claim for each claim of the tests, and one runner with no claim.
type openerEnv struct {
	t      *testing.T
	server *httptest.Server
	client *session.Client

	pool  string
	claim [4]openerClaim
	// noClaim is a runner of the pool of the tests that holds no claim.
	noClaim openerRunner
}

// newOpenerEnv starts the server and seeds it: the namespace, the workspace,
// the pool with its proxy settings, and one claim for each runner.
func newOpenerEnv(t *testing.T) *openerEnv {
	t.Helper()

	ctx := t.Context()

	st, err := dustpan.OpenStore(ctx, "sqlite:"+filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	blobs, err := fs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := blobs.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	authn, err := identity.NewStaticToken("admin", openerAdminToken)
	if err != nil {
		t.Fatalf("authenticator: %v", err)
	}

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("key wrapper: %v", err)
	}

	srv, err := dustpan.NewServer(
		dustpan.WithInstallation("eu-west"),
		dustpan.WithPublicURL(openerPublicURL),
		dustpan.WithBuiltinStore(st),
		dustpan.WithSettings(st.SettingStore(), append(cli.SettingDeclarations(), st.SettingDeclarations()...), nil),
		dustpan.WithSecretWrapper(wrapper),
		dustpan.WithBlobStore(blobs),
		dustpan.WithAuthenticator(authn),
	)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// The server serves only after its start steps ran.
	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("start the server: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := srv.Close(); closeErr != nil {
			t.Errorf("close the server: %v", closeErr)
		}
	})

	client := &session.Client{
		Server: openerPublicURL, Transport: openerTransport{base: ts.URL, client: ts.Client()},
		Release: openerRelease, Now: nil, StepUser: nil,
	}

	e := &openerEnv{
		t:       t,
		server:  ts,
		client:  client,
		pool:    "",
		claim:   [4]openerClaim{},
		noClaim: openerRunner{key: nil, id: ""},
	}

	e.call(http.MethodPost, "/api/server/namespaces", `{"name":"acme"}`, http.StatusCreated)
	e.call(http.MethodPost, "/api/v2/organizations/acme/workspaces",
		`{"data":{"type":"workspaces","attributes":{"name":"web"}}}`, http.StatusCreated)

	// Only a claim of a unit with proxy rules gets the upstream credential.
	e.call(http.MethodPut, "/api/dustpan/v1/namespaces/acme/proxy-rules",
		`{"rules":[{"id":"status","operations":["plan"],"host":"status.example.com","mode":"tunnel"}]}`, http.StatusOK)

	e.pool = e.createPool("builders")
	e.noClaim = e.joinRunner(e.pool, "opener-z")

	names := []string{"a", "b", "c", "d"}

	for i := range e.claim {
		rn := e.joinRunner(e.pool, "opener-"+names[i])
		job := e.queueJob("builders")
		e.claim[i] = e.claimFor(rn, job)
	}

	return e
}

// call sends one authenticated request of the administrator and fails the
// test when the answer has another status. It returns the body.
func (e *openerEnv) call(method, path, body string, want int) string {
	e.t.Helper()

	req, err := http.NewRequestWithContext(e.t.Context(), method, e.server.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatalf("build %s %s: %v", method, path, err)
	}

	req.Header.Set("Authorization", "Bearer "+openerAdminToken)

	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := e.server.Client().Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}

	data, err := io.ReadAll(resp.Body)
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		e.t.Fatalf("read %s %s: %v", method, path, err)
	}

	if resp.StatusCode != want {
		e.t.Fatalf("%s %s = %d %s, want %d", method, path, resp.StatusCode, data, want)
	}

	return string(data)
}

// createPool makes the pool of the tests with the proxy settings of the pool,
// and returns its ID.
func (e *openerEnv) createPool(name string) string {
	e.t.Helper()

	answer := e.call(http.MethodPost, "/api/dustpan/v1/namespaces/acme/runner-pools",
		`{"name":"`+name+`","purpose":"jobs"}`, http.StatusCreated)

	var pool struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal([]byte(answer), &pool); err != nil || pool.ID == "" {
		e.t.Fatalf("pool answer %s is not a pool: %v", answer, err)
	}

	e.call(http.MethodPut, "/api/dustpan/v1/namespaces/acme/runner-pools/"+pool.ID+"/proxy-settings",
		`{"allowedRanges":["10.20.0.0/16"],"upstreamProxy":"`+openerUpstream+`",`+
			`"upstreamCredential":{"username":"`+openerUpstreamUser+`","password":"`+openerUpstreamPassword+`"}}`,
		http.StatusOK)

	return pool.ID
}

// joinRunner makes a join token of the pool and joins the runner with a new
// key.
func (e *openerEnv) joinRunner(pool, name string) openerRunner {
	e.t.Helper()

	answer := e.call(http.MethodPost, "/api/dustpan/v1/namespaces/acme/runner-pools/"+pool+"/join-tokens",
		"", http.StatusCreated)

	var created struct {
		Token string `json:"token"`
	}

	if err := json.Unmarshal([]byte(answer), &created); err != nil || created.Token == "" {
		e.t.Fatalf("join token answer %s is not a token: %v", answer, err)
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		e.t.Fatalf("generate the key of the runner: %v", err)
	}

	raw, err := json.Marshal(protocol.JoinRequest{
		Token: created.Token, Pool: pool, Name: name, Kind: string(runner.KindMachine),
		Isolation: string(runner.IsolationGVisor), Labels: nil, PublicKey: pub,
		Proof: ed25519.Sign(priv, runner.JoinChallenge(e.client.Server, pool, name, created.Token)),
	})
	if err != nil {
		e.t.Fatalf("encode the join request: %v", err)
	}

	resp, err := e.client.Send(e.t.Context(), &session.Request{
		Method: http.MethodPost, Path: protocol.PathJoin, Body: raw, Header: nil, NewConn: false,
	})
	if err != nil || resp.Status != http.StatusOK {
		e.t.Fatalf("join of %s = %+v, %v; want 200", name, resp, err)
	}

	var joined protocol.JoinResponse
	if err := json.Unmarshal(resp.Body, &joined); err != nil || joined.Runner == "" {
		e.t.Fatalf("the join answer %s is not a runner: %v", resp.Body, err)
	}

	return openerRunner{key: priv, id: joined.Runner}
}

// queueJob starts a plan job on the workspace web in the pool of name pool
// and returns the ID of the job.
func (e *openerEnv) queueJob(pool string) string {
	e.t.Helper()

	answer := e.call(http.MethodPost, "/api/dustpan/v1/namespaces/acme/jobs",
		`{"unit":{"tool":"opentofu","name":"web"},"operation":"plan","pool":"`+pool+`",`+
			`"location":{"repository":"acme/infra","ref":"main","directory":"net"},"reason":"opener"}`,
		http.StatusCreated)

	var doc struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal([]byte(answer), &doc); err != nil || doc.ID == "" {
		e.t.Fatalf("job answer %s is not a job: %v", answer, err)
	}

	return doc.ID
}

// claimFor polls for the job of the runner and asks for the handoff token of
// the claim, as a runner does before it starts its launcher.
func (e *openerEnv) claimFor(rn openerRunner, jobID string) openerClaim {
	e.t.Helper()

	resp, err := e.client.Signed(e.t.Context(), rn.key, rn.id, &session.Request{
		Method: http.MethodPost, Path: protocol.PathPoll,
		Body:   openerJSON(e.t, protocol.PollRequest{Wait: 0, AssignmentVersion: runner.AssignmentVersion}),
		Header: nil, NewConn: false,
	}, nil)
	if err != nil || resp.Status != http.StatusOK {
		e.t.Fatalf("poll of %s = %+v, %v; want 200", rn.id, resp, err)
	}

	var work protocol.Work
	if derr := json.Unmarshal(resp.Body, &work); derr != nil || work.Job != jobID || work.Operation == "" {
		e.t.Fatalf("work = %s, want the job %s: %v", resp.Body, jobID, derr)
	}

	path := strings.NewReplacer("{operation}", work.Operation).Replace(protocol.PathClaimHandoff)

	resp, err = e.client.Signed(e.t.Context(), rn.key, rn.id, &session.Request{
		Method: http.MethodPost, Path: path, Body: nil, Header: nil, NewConn: false,
	}, nil)
	if err != nil || resp.Status != http.StatusOK {
		e.t.Fatalf("handoff of %s = %+v, %v; want 200", rn.id, resp, err)
	}

	var hr protocol.HandoffResponse
	if err := json.Unmarshal(resp.Body, &hr); err != nil || hr.HandoffToken == "" {
		e.t.Fatalf("the handoff answer %s is not a token: %v", resp.Body, err)
	}

	return openerClaim{operation: work.Operation, runner: rn, handoff: hr.HandoffToken}
}

// openerJSON encodes body as JSON, or fails the test.
func openerJSON(t *testing.T, body any) []byte {
	t.Helper()

	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	return raw
}

// openerOpener returns the opener client of the runner of the claim.
func openerOpener(e *openerEnv, rn openerRunner) *runnerproxysvc.OpenerClient {
	return runnerproxysvc.NewOpenerClient(e.client, rn.id, rn.key)
}

// openerScriptedHandoff is the handoff value of the scripts of the mapping
// test. The transport of the script never sends it to a server.
const openerScriptedHandoff = "dph_opener-test-value-0123456789abcdef"

// TestOpenerOpensProxySession checks the happy path of the opener client
// against the real runner API handler: the runner key asks for the proxy
// handoff token, the exchange opens the proxy session, and the opener reads
// the assignment and the credential of the upstream proxy of the pool.
func TestOpenerOpensProxySession(t *testing.T) {
	t.Parallel()

	e := newOpenerEnv(t)

	opened, err := openerOpener(e, e.claim[0].runner).Open(t.Context(), e.claim[0].operation)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	if opened.Assignment.Namespace != "acme" || opened.Assignment.Unit == "" ||
		opened.Assignment.Operation != "plan" || opened.Assignment.ServerHost == "" {
		t.Fatalf("assignment = %+v, want the assignment of the claim", opened.Assignment)
	}

	if opened.Upstream == nil || opened.Upstream.Username != openerUpstreamUser {
		t.Fatalf("upstream credential = %+v, want the credential of the pool", opened.Upstream)
	}

	// The credential of the pool never reaches an assignment of the opener.
	if strings.Contains(fmt.Sprintf("%+v", opened.Assignment), openerUpstreamPassword) {
		t.Fatal("the assignment holds the password of the upstream proxy")
	}
}

// TestOpenerRefusesNoUpstream checks that a pool with no upstream proxy gets
// no credential, and no error.
func TestOpenerRefusesNoUpstream(t *testing.T) {
	t.Parallel()

	e := newOpenerEnv(t)

	e.call(http.MethodPut, "/api/dustpan/v1/namespaces/acme/runner-pools/"+e.pool+"/proxy-settings",
		`{"allowedRanges":["10.20.0.0/16"],"upstreamProxy":""}`, http.StatusOK)

	opened, err := openerOpener(e, e.claim[1].runner).Open(t.Context(), e.claim[1].operation)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	if opened.Upstream != nil {
		t.Fatalf("upstream credential = %+v, want none for a pool with no upstream proxy", opened.Upstream)
	}
}

// TestOpenerHostileCases is the table of hostile cases against the real
// runner API handler: a handoff token of another kind, a replayed handoff
// token, a proof of another claim, and a runner key with no claim action.
// Each case is refused, and no answer opens a session. Each case uses its own
// claim, so the subtests run in parallel.
func TestOpenerHostileCases(t *testing.T) {
	t.Parallel()

	e := newOpenerEnv(t)

	// The opener of claim 0 consumes the proxy handoff token of claim 0, as
	// the coordinator does before the proxy starts.
	if _, err := openerOpener(e, e.claim[0].runner).Open(t.Context(), e.claim[0].operation); err != nil {
		t.Fatalf("Open: %v", err)
	}

	tests := []struct {
		name string
		send func(t *testing.T) *session.Response
	}{
		{
			name: "a launcher handoff token of another claim",
			send: func(t *testing.T) *session.Response {
				t.Helper()

				return openerExchange(t, e, e.claim[3].handoff, e.claim[3].handoff)
			},
		},
		{
			// The body carries the token of claim 2, and the proof signs the
			// challenge of the token of claim 0, which another runner holds.
			name: "a proof of another claim",
			send: func(t *testing.T) *session.Response {
				t.Helper()

				token := e.openerHandoffToken(t, e.claim[2])

				return openerExchange(t, e, token, e.claim[0].handoff)
			},
		},
		{
			name: "a replayed handoff token",
			send: func(t *testing.T) *session.Response {
				t.Helper()

				token := e.openerHandoffToken(t, e.claim[1])
				openerExchange(t, e, token, token)

				return openerExchange(t, e, token, token)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			resp := tt.send(t)
			if resp.Status < http.StatusBadRequest {
				t.Fatalf("%s = %d %s, want a refusal", tt.name, resp.Status, resp.Body)
			}
		})
	}

	t.Run("a runner key with no claim action", func(t *testing.T) {
		t.Parallel()

		path := strings.NewReplacer("{operation}", e.claim[0].operation).Replace(protocol.PathClaimProxyHandoff)

		resp, err := e.client.Signed(t.Context(), e.noClaim.key, e.noClaim.id, &session.Request{
			Method: http.MethodPost, Path: path, Body: nil, Header: nil, NewConn: false,
		}, nil)
		if err != nil {
			t.Fatalf("proxy handoff of the runner with no claim: %v", err)
		}

		if resp.Status < http.StatusBadRequest {
			t.Fatalf("proxy handoff of the runner with no claim = %d %s, want a refusal", resp.Status, resp.Body)
		}
	})
}

// openerHandoffToken asks for the proxy handoff token of the claim with the
// key of its runner.
func (e *openerEnv) openerHandoffToken(t *testing.T, c openerClaim) string {
	t.Helper()

	path := strings.NewReplacer("{operation}", c.operation).Replace(protocol.PathClaimProxyHandoff)

	resp, err := e.client.Signed(t.Context(), c.runner.key, c.runner.id, &session.Request{
		Method: http.MethodPost, Path: path, Body: nil, Header: nil, NewConn: false,
	}, nil)
	if err != nil || resp.Status != http.StatusOK {
		t.Fatalf("proxy handoff = %+v, %v; want 200", resp, err)
	}

	var hr protocol.HandoffResponse
	if err := json.Unmarshal(resp.Body, &hr); err != nil || hr.HandoffToken == "" {
		t.Fatalf("the answer %s is not a handoff token: %v", resp.Body, err)
	}

	return hr.HandoffToken
}

// openerExchange sends one exchange of a proxy session by hand: the body
// carries the token of bodyToken, and the proof signs the challenge of
// proofToken with the key of a session that the sender makes.
func openerExchange(t *testing.T, e *openerEnv, bodyToken, proofToken string) *session.Response {
	t.Helper()

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("make the session key: %v", err)
	}

	challenge := runner.SessionChallenge(e.client.Server, proofToken, runner.Key{Public: pub, CreatedAt: time.Time{}})

	raw, err := json.Marshal(protocol.SessionRequest{
		HandoffToken: bodyToken, PublicKey: pub, Release: openerRelease,
		Proof: ed25519.Sign(priv, challenge), StepUser: nil,
	})
	if err != nil {
		t.Fatalf("encode the exchange: %v", err)
	}

	tok := sha256.Sum256([]byte(bodyToken))

	resp, err := e.client.Signed(t.Context(), priv, hex.EncodeToString(tok[:]), &session.Request{
		Method: http.MethodPost, Path: protocol.PathProxySession, Body: raw,
		Header: map[string]string{"Content-Type": "application/json"}, NewConn: false,
	}, nil)
	if err != nil {
		t.Fatalf("exchange the proxy session: %v", err)
	}

	return resp
}

// openerScripted is a transport that answers each call with the next step of
// its script, and fails the test when a call takes another path.
type openerScripted struct {
	t     *testing.T
	steps []openerStep
	i     int
}

// openerStep is one answer of the script.
type openerStep struct {
	path   string
	status int
	body   string
	// fail makes the transport return no answer, as a server that is down
	// does.
	fail bool
}

// Do implements session.Transport.
func (tr *openerScripted) Do(_ context.Context, req *session.Request) (*session.Response, error) {
	if tr.i >= len(tr.steps) {
		tr.t.Fatalf("unexpected call %s %s", req.Method, req.Path)
	}

	step := tr.steps[tr.i]
	tr.i++

	if req.Path != step.path {
		tr.t.Fatalf("call path %s, want %s", req.Path, step.path)
	}

	if step.fail {
		return nil, errTransportDown
	}

	return &session.Response{Status: step.status, Body: []byte(step.body), RetryAfter: 0}, nil
}

// openerClientWith returns an opener client on the transport tr.
func openerClientWith(t *testing.T, tr session.Transport) *runnerproxysvc.OpenerClient {
	t.Helper()

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	client := &session.Client{
		Server: "https://dustpan.test", Transport: tr, Release: openerRelease, Now: nil, StepUser: nil,
	}

	return runnerproxysvc.NewOpenerClient(client, "runner-1", priv)
}

// openerTokenBody is the body of a handoff answer of the script.
func openerTokenBody() string {
	return `{"handoffToken":"` + openerScriptedHandoff + `","expiresAt":"2026-01-01T00:00:00Z"}`
}

// openerErrorBody is the body of a refusal of the script.
func openerErrorBody(code, message string) string {
	return `{"code":"` + code + `","message":"` + message + `"}`
}

// openerRule is the proxy rule of the session answer of the script.
func openerRule() protocol.ProxyRule {
	var r protocol.ProxyRule

	r.Scope, r.ID, r.Operations = "unit", "status", []string{"plan"}
	r.Host, r.Port, r.Mode = "status.example.com", 443, "tunnel"

	return r
}

// openerSessionBody is the body of a session answer of the script, with the proxy
// rules rules.
func openerSessionBody(rules ...protocol.ProxyRule) string {
	assignment := protocol.ProxyAssignment{
		Namespace: "acme", Unit: "opentofu:acme:web", Operation: "plan", Rules: rules, RulesDigest: "sha256:x",
		ServerHost: "dustpan.test", AllowedRanges: nil, UpstreamURL: "",
	}

	raw, err := json.Marshal(protocol.ProxySessionResponse{
		Session: "ps-1", ExpiresAt: time.Time{}.Add(time.Hour), Lease: 0, Assignment: assignment,
	})
	if err != nil {
		return "{}"
	}

	return string(raw)
}

// openerHandoffStep returns the first step of a script: the answer of the
// proxy handoff path.
func openerHandoffStep(status int, body string) openerStep {
	return openerStep{
		path: "/runner/v1/claims/op-1/proxy-handoff", status: status, body: body, fail: false,
	}
}

// openerSessionStep returns the step of a script that answers the proxy
// session path.
func openerSessionStep(status int, body string) openerStep {
	return openerStep{path: "/runner/v1/proxy/session", status: status, body: body, fail: false}
}

// openerUpstreamStep returns the step of a script that answers the upstream
// credential path.
func openerUpstreamStep(status int, body string) openerStep {
	return openerStep{
		path: "/runner/v1/proxy/session/upstream-credential", status: status, body: body, fail: false,
	}
}

// wantOpenError returns the assert of a refusal: an *OpenError with code, and
// none of the needles in its text.
func wantOpenError(code string, needles ...string) func(*testing.T, runnerproxysvc.Opened, error) {
	return func(t *testing.T, _ runnerproxysvc.Opened, err error) {
		t.Helper()

		if err == nil {
			t.Fatal("Open = nil error, want one")
		}

		oe, ok := errors.AsType[*runnerproxysvc.OpenError](err)
		if !ok {
			t.Fatalf("Open = %v, want an *OpenError", err)
		}

		if oe.Code != code {
			t.Errorf("code = %q, want %q", oe.Code, code)
		}

		for _, needle := range needles {
			if strings.Contains(err.Error(), needle) {
				t.Errorf("the error %q holds %q", err, needle)
			}
		}
	}
}

// wantTransportError returns the assert of a call that got no answer: an
// error that is no *OpenError and wraps the sentinel of the transport.
func wantTransportError(t *testing.T, _ runnerproxysvc.Opened, err error) {
	t.Helper()

	if err == nil {
		t.Fatal("Open = nil error, want one")
	}

	if _, ok := errors.AsType[*runnerproxysvc.OpenError](err); ok {
		t.Errorf("the transport error %v is an *OpenError", err)
	}

	if !errors.Is(err, session.ErrUnavailable) {
		t.Errorf("the transport error %v does not wrap ErrUnavailable", err)
	}
}

// wantNoUpstream returns the assert of a pool with no upstream proxy: no
// error, no credential, and the assignment of the answer.
func wantNoUpstream(t *testing.T, opened runnerproxysvc.Opened, err error) {
	t.Helper()

	if err != nil {
		t.Fatalf("Open = %v, want nil", err)
	}

	if opened.Upstream != nil {
		t.Errorf("upstream credential = %+v, want nil", opened.Upstream)
	}

	if opened.Assignment.Operation != "plan" {
		t.Errorf("assignment = %+v, want the assignment of the answer", opened.Assignment)
	}
}

// wantShapeError returns the assert of an answer of another shape: an error,
// and no credential.
func wantShapeError(t *testing.T, _ runnerproxysvc.Opened, err error) {
	t.Helper()

	if err == nil {
		t.Fatal("Open = nil error, want one")
	}
}

// TestOpenerRefusalCodes checks the mapping of the refusals of the server:
// a code of the protocol is an *OpenError with the code, so the coordinator
// ends the claim failed on it, and no text of an answer and no credential
// reaches an error.
func TestOpenerRefusalCodes(t *testing.T) {
	t.Parallel()

	handoff := openerScriptedHandoff

	tests := map[string]struct {
		steps  []openerStep
		assert func(*testing.T, runnerproxysvc.Opened, error)
	}{
		"rules-not-renderable": {
			steps: []openerStep{
				openerHandoffStep(http.StatusOK, openerTokenBody()),
				openerSessionStep(http.StatusUnprocessableEntity,
					openerErrorBody(protocol.ErrorRulesNotRenderable, "the rules do not render")),
			},
			assert: wantOpenError(protocol.ErrorRulesNotRenderable),
		},
		"claim-lost": {
			steps: []openerStep{
				openerHandoffStep(http.StatusConflict,
					openerErrorBody(protocol.ErrorClaimLost, "the claim is lost")),
			},
			assert: wantOpenError(protocol.ErrorClaimLost),
		},
		"bad proof": {
			steps: []openerStep{
				openerHandoffStep(http.StatusOK, openerTokenBody()),
				openerSessionStep(http.StatusUnauthorized,
					openerErrorBody(protocol.ErrorBadProof, "the proof is not valid")),
			},
			assert: wantOpenError(protocol.ErrorBadProof),
		},
		"hostile code": {
			steps: []openerStep{
				openerHandoffStep(http.StatusTeapot,
					openerErrorBody("x\r\nforged-code", "hostile")),
			},
			assert: wantOpenError("unavailable", "forged", "\r"),
		},
		"message with a secret": {
			steps: []openerStep{
				openerHandoffStep(http.StatusUnauthorized,
					openerErrorBody(protocol.ErrorBadProof, "the value "+handoff+" leaked")),
			},
			assert: wantOpenError(protocol.ErrorBadProof, handoff),
		},
		"transport error": {
			steps: []openerStep{
				{path: "/runner/v1/claims/op-1/proxy-handoff", status: 0, body: "", fail: true},
			},
			assert: wantTransportError,
		},
		"not a handoff token": {
			steps: []openerStep{
				openerHandoffStep(http.StatusOK, "{}"),
			},
			assert: wantShapeError,
		},
		"no proxy rule": {
			// The script has no step for the credential: the opener does not ask.
			steps: []openerStep{
				openerHandoffStep(http.StatusOK, openerTokenBody()),
				openerSessionStep(http.StatusOK, openerSessionBody()),
			},
			assert: wantNoUpstream,
		},
		"isolation refused": {
			steps: []openerStep{
				openerHandoffStep(http.StatusForbidden,
					openerErrorBody(protocol.ErrorIsolationRefused, "the isolation cannot keep the rules")),
			},
			assert: wantOpenError(protocol.ErrorIsolationRefused),
		},
		"no upstream": {
			steps: []openerStep{
				openerHandoffStep(http.StatusOK, openerTokenBody()),
				openerSessionStep(http.StatusOK, openerSessionBody(openerRule())),
				openerUpstreamStep(http.StatusNotFound,
					openerErrorBody(protocol.ErrorNoUpstream, "the pool has no upstream proxy")),
			},
			assert: wantNoUpstream,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			opened, err := openerClientWith(t, &openerScripted{
				t: t, steps: tt.steps, i: 0,
			}).Open(t.Context(), "op-1")

			tt.assert(t, opened, err)
		})
	}
}

// TestOpenerReleasesAClaim proves that the opener releases a claim with the
// proof of the runner key, and returns an *OpenError for a refusal of the
// server and an error for a call that got no answer.
func TestOpenerReleasesAClaim(t *testing.T) {
	t.Parallel()

	exit := 67
	req := protocol.ReleaseRequest{Reason: protocol.ReleaseReasonLauncherExit, ExitCode: &exit, Refusal: ""}
	path := strings.NewReplacer("{operation}", "op-1").Replace(protocol.PathClaimRelease)

	t.Run("released", func(t *testing.T) {
		t.Parallel()

		c := openerClientWith(
			t,
			&openerScripted{
				t:     t,
				steps: []openerStep{{path: path, status: http.StatusNoContent, body: "", fail: false}},
				i:     0,
			},
		)
		if err := c.Release(t.Context(), "op-1", req); err != nil {
			t.Fatalf("Release = %v, want nil", err)
		}
	})

	t.Run("refused", func(t *testing.T) {
		t.Parallel()

		body := openerErrorBody(protocol.ErrorInvalid, "no")
		c := openerClientWith(t, &openerScripted{
			t: t, steps: []openerStep{{path: path, status: http.StatusBadRequest, body: body, fail: false}}, i: 0,
		})

		var oe *runnerproxysvc.OpenError
		if err := c.Release(t.Context(), "op-1", req); !errors.As(err, &oe) || oe.Code != protocol.ErrorInvalid {
			t.Fatalf("Release = %v, want an OpenError with the code invalid", err)
		}
	})

	t.Run("no answer", func(t *testing.T) {
		t.Parallel()

		c := openerClientWith(
			t,
			&openerScripted{t: t, steps: []openerStep{{path: path, status: 0, body: "", fail: true}}, i: 0},
		)
		if err := c.Release(t.Context(), "op-1", req); !errors.Is(err, errTransportDown) {
			t.Fatalf("Release = %v, want the transport error", err)
		}
	})

	// A hostile operation never reaches a path: the script has no step, so a
	// call would fail the test.
	for _, op := range []string{"", "../x", "a/b", "op 1", "op\r\nx", strings.Repeat("a", 129)} {
		t.Run("operation "+strconv.Quote(op), func(t *testing.T) {
			t.Parallel()

			c := openerClientWith(t, &openerScripted{t: t, steps: nil, i: 0})
			if err := c.Release(t.Context(), op, req); err == nil {
				t.Fatal("Release = nil, want an error for an operation that is not valid")
			}
		})
	}
}

// quoteTransport is a transport that quotes a secret in the error of the call to
// path, as a transport that cannot read an answer does.
type quoteTransport struct {
	next         session.Transport
	path, secret string
}

func (q quoteTransport) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	if req.Path == q.path {
		return nil, fmt.Errorf("%w: malformed answer %s to %s", errTransportDown, q.secret, req.Body)
	}

	resp, err := q.next.Do(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("send to the next transport: %w", err)
	}

	return resp, nil
}

// TestOpenErrorHoldsNoProxyToken checks an error of the transport that quotes the
// request or an answer with a token that the client never read.
func TestOpenErrorHoldsNoProxyToken(t *testing.T) {
	t.Parallel()

	for name, path := range map[string]string{
		"handoff": strings.Replace(protocol.PathClaimProxyHandoff, "{operation}", "op-1", 1),
		"session": protocol.PathProxySession,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			token, unknown := openerScriptedHandoff, "dph_"+rand.Text()
			steps := []openerStep{openerHandoffStep(http.StatusOK, openerTokenBody())}
			c := openerClientWith(t, quoteTransport{
				next: &openerScripted{t: t, steps: steps, i: 0}, path: path, secret: unknown,
			})

			_, err := c.Open(t.Context(), "op-1")
			if err == nil || !errors.Is(err, session.ErrUnavailable) || !errors.Is(err, errTransportDown) {
				t.Fatalf("Open = %v, want ErrUnavailable with its cause", err)
			}

			if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), unknown) {
				t.Fatalf("Open = %v, want no token", err)
			}
		})
	}
}

// unsafeTextError is an error of a transport that breaks the rule of
// session.SafeError: its safe text quotes the request.
type unsafeTextError struct{ error }

func (e unsafeTextError) SafeText() string { return e.Error() }

// unsafeTransport is quoteTransport with errors of the type unsafeTextError.
type unsafeTransport struct{ next quoteTransport }

func (u unsafeTransport) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	resp, err := u.next.Do(ctx, req)
	if err != nil {
		return nil, unsafeTextError{err}
	}

	return resp, nil
}

// TestOpenChecksTheSafeTextForTheToken checks the opener alone: the safe text of
// the transport holds the token that the opener sent.
func TestOpenChecksTheSafeTextForTheToken(t *testing.T) {
	t.Parallel()

	token := openerScriptedHandoff
	steps := []openerStep{openerHandoffStep(http.StatusOK, openerTokenBody())}
	c := openerClientWith(t, unsafeTransport{quoteTransport{
		next: &openerScripted{t: t, steps: steps, i: 0}, path: protocol.PathProxySession, secret: "",
	}})

	_, err := c.Open(t.Context(), "op-1")
	if err == nil || strings.Contains(err.Error(), token) || !errors.Is(err, session.ErrUnavailable) {
		t.Fatalf("Open = %v, want ErrUnavailable and no token", err)
	}
}
