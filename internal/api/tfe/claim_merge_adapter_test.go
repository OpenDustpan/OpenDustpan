package tfe_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func TestUploadRoutes_ScopeUnchanged(t *testing.T) {
	t.Parallel()
	routes := map[string]tfe.Route{}
	for _, route := range newProductionHandler(t).Routes() {
		routes[route.Method+" "+route.Path] = route
	}
	checkUploadRoutesDeclared(t, routes)
	for _, path := range uploadPatterns() {
		if a := routes[path].Actions; len(a) != 1 || a[0] != identity.ActionUnitWrite {
			t.Errorf("%s actions = %v", path, a)
		}
	}
}

func TestUploadRoute_MergeRefusalAudit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{workspace.ErrClaimEnded, 409, "claim.ended"},
		{workspace.ErrBaseSuperseded, 409, "state-version.base-superseded"},
		{errors.Join(workspace.ErrInstanceConflict, workspace.ErrConcurrentModification), 409, "state-version.instance-conflict"},
		{workspace.ErrWholeUnitLocked, 423, "state-version.whole-unit-locked"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			store := new(memAuditStore)
			rec := putDeniedUpload(t, newDenialHandler(t, tc.err, store))
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("got %d %s", rec.Code, rec.Body)
			}
			entries := deniedEntries(store)
			if len(entries) != 1 || entries[0].Subject != "tester" || entries[0].Namespace != "acme" ||
				entries[0].Action != string(identity.ActionUnitWrite) ||
				!strings.Contains(entries[0].Reason, tc.code) {
				t.Fatalf("denials = %+v", entries)
			}
		})
	}
}

// TestUploadRoute_DenialAudit sends each capability refusal straight to
// PUT /api/v2/state-uploads/{id}/{token} on a real store, with no
// Authorization header: a malformed capability, the capability of another
// version, and a retry of a finalized version with the same capability and
// other bytes. Each case answers 403 state-version.upload-denied, writes
// exactly one denial entry for unit:write and changes no state. The first two
// cases fail when the record call of the capability check is removed, the
// third when the record call of a verified denial is removed.
func TestUploadRoute_DenialAudit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// target returns the upload path from the upload paths of the
		// finalized version a and the pending version b.
		target func(a, b createTestResource) string
		// content returns the body of the upload.
		content func(bodyA, bodyB string) string
		subject string
	}{
		{
			name: "malformed capability",
			target: func(_, b createTestResource) string {
				return "/api/v2/state-uploads/" + b.ID + "/malformed"
			},
			content: func(_, bodyB string) string { return bodyB },
			subject: "state-upload-capability",
		},
		{
			name: "capability of another version",
			target: func(a, b createTestResource) string {
				return strings.Replace(uploadPathOf(t, a.Attributes.UploadURL), a.ID, b.ID, 1)
			},
			content: func(_, bodyB string) string { return bodyB },
			subject: "state-upload-capability",
		},
		{
			name:    "retry of a finalized version with other bytes",
			target:  func(a, _ createTestResource) string { return uploadPathOf(t, a.Attributes.UploadURL) },
			content: func(_, bodyB string) string { return bodyB },
			subject: "tester",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			env := newDenialAuditEnv(t)
			before := deniedEntriesWithReason(env.entries, "")

			rec := httptest.NewRecorder()
			env.handler.ServeHTTP(rec, uploadRequest(t, tc.target(env.a, env.b), tc.content(env.bodyA, env.bodyB)))
			checkJSONAPIError(t, rec, http.StatusForbidden)
			if !strings.Contains(rec.Body.String(), "state-version.upload-denied") {
				t.Fatalf("body = %s, want state-version.upload-denied", rec.Body)
			}

			denied := deniedSince(env.entries, len(before))
			if len(denied) != 1 || denied[0].Subject != tc.subject ||
				denied[0].Action != string(identity.ActionUnitWrite) || denied[0].Reason == "" {
				t.Fatalf("denials = %+v, want one unit:write denial of %s with a reason", denied, tc.subject)
			}

			current, err := env.svc.Current(t.Context(), env.ws)
			if err != nil || current.ID != workspace.StateVersionID(env.a.ID) {
				t.Fatalf("current = %s, %v; want the unchanged version %s", current.ID, err, env.a.ID)
			}
		})
	}
}

// denialAuditEnv is a TFE handler on a real store with a recording audit
// store, one finalized version a and one pending version b.
type denialAuditEnv struct {
	handler      *tfe.Handler
	svc          *workspace.Service
	entries      *testAudit
	ws           workspace.ID
	a, b         createTestResource
	bodyA, bodyB string
}

// newDenialAuditEnv creates the workspace, creates and uploads version a,
// and creates version b with no upload.
func newDenialAuditEnv(t *testing.T) denialAuditEnv {
	t.Helper()

	store := sealedTestStore(t)
	namespaces := sealedTestNamespaces(t, store)
	svc := sealedTestWorkspaces(t, store, namespaces, sealedTestSecrets(t, store, namespaces), sealedTestBlobs(t))
	ws := sealedTestWorkspace(t, store, namespaces, svc)
	entries := newTestAudit()
	handler := newTwoTokenHandlerWithAudit(t, svc, newFakeGuard(nil), entries)
	path := "/api/v2/workspaces/" + ws.ID.String() + "/state-versions"
	create := func(body, serial string) createTestResource {
		req := createStateRequest(t, path, strings.Replace(sealedCreateBody(body), `"serial":4`, `"serial":`+serial, 1))
		req.Header.Set("Authorization", "Bearer token-a")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		return decodeCreateDoc(t, rec).Data
	}
	bodyA := stateWithOutputs("{}")
	a := create(bodyA, "4")
	putUploadPath(t, handler, a.Attributes.UploadURL, bodyA)
	bodyB := strings.Replace(stateWithOutputs(`{"x":{"value":"b","type":"string"}}`), `"serial":4`, `"serial":5`, 1)
	b := create(bodyB, "5")

	return denialAuditEnv{
		handler: handler,
		svc:     svc,
		entries: entries,
		ws:      ws.ID,
		a:       a,
		b:       b,
		bodyA:   bodyA,
		bodyB:   bodyB,
	}
}

// uploadPathOf returns the path of an absolute upload URL.
func uploadPathOf(t *testing.T, rawURL string) string {
	t.Helper()

	u, err := url.Parse(rawURL)
	if err != nil || !u.IsAbs() {
		t.Fatalf("upload URL = %q, want an absolute URL", rawURL)
	}

	return u.EscapedPath()
}

// claimMergeEnv is a TFE handler on a real store with a recording audit
// store. The workspace has one finalized base version, the accepted claims of
// job-a (aws_instance.a) and job-b (aws_instance.b) on that base, and the
// lock of the tester.
type claimMergeEnv struct {
	handler  *tfe.Handler
	svc      *workspace.Service
	store    *sqlite.Store
	registry *workspace.ClaimRegistry
	entries  *testAudit
	fence    namespace.Fence
	ws       workspace.ID
	base     createTestResource
	baseBody string
}

func newClaimMergeEnv(t *testing.T) claimMergeEnv {
	t.Helper()
	ctx := t.Context()
	store := sealedTestStore(t)
	namespaces := sealedTestNamespaces(t, store)
	svc := sealedTestWorkspaces(t, store, namespaces, sealedTestSecrets(t, store, namespaces), sealedTestBlobs(t))
	ws := sealedTestWorkspace(t, store, namespaces, svc)
	entries := newTestAudit()
	handler := newTwoTokenHandlerWithAudit(t, svc, newFakeGuard(nil), entries)
	baseBody := stateWithOutputs("{}")
	baseReq := createStateRequest(t, "/api/v2/workspaces/"+ws.ID.String()+"/state-versions", sealedCreateBody(baseBody))
	baseReq.Header.Set("Authorization", "Bearer token-a")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, baseReq)
	base := decodeCreateDoc(t, rec).Data
	putUploadPath(t, handler, base.Attributes.UploadURL, baseBody)
	if _, err := svc.Unlock(ctx, ws.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	ns, err := namespaces.Get(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := workspace.NewClaimRegistry(
		workspace.ClaimRegistryConfig{
			Workspaces: store,
			Versions:   store,
			Deleted:    nil,
			Manual:     nil,
			Store:      store,
			Now:        nil,
			Lease:      0,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		var entry audit.Entry
		entry.Namespace = "acme"
		entry.Subject = "tester"
		entry.Action = "unit:claim-register"
		entry.Object = "unit:opentofu:acme/web"
		entry.Channel = audit.ChannelAPI
		entry.Kind = audit.KindChange
		entry.Outcome = audit.OutcomeSuccess
		_, err = registry.Register(
			ctx,
			&workspace.RegisterClaimRequest{
				WorkspaceID: ws.ID,
				Base:        workspace.StateVersionID(base.ID),
				Addresses:   []string{"aws_instance." + name},
				Replace:     false,
				Principal:   "tester",
				JobID:       "job-" + name,
				Trigger:     "",
				ViaJobToken: true,
				Audit:       entry,
			},
			ns.Fence(),
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = svc.Lock(ctx, ws.ID, "tester", "apply"); err != nil {
		t.Fatal(err)
	}

	return claimMergeEnv{
		handler: handler, svc: svc, store: store, registry: registry, entries: entries, fence: ns.Fence(),
		ws: ws.ID, base: base, baseBody: baseBody,
	}
}

// body returns a state of serial 5 on the base that adds the instance
// aws_instance.<name>.
func (e claimMergeEnv) body(name string) string {
	return strings.Replace(
		strings.Replace(e.baseBody, `"serial":4`, `"serial":5`, 1),
		`"resources":[]`,
		`"resources":[{"mode":"managed","type":"aws_instance","name":"`+name+`","provider":"aws","instances":[{"attributes":{"id":"`+name+`"}}]}]`,
		1,
	)
}

// createAs sends the create of a state version with content and the bearer
// token bearer, and returns the answer.
func (e claimMergeEnv) createAs(t *testing.T, bearer, content string) *httptest.ResponseRecorder {
	t.Helper()
	req := createStateRequest(t, "/api/v2/workspaces/"+e.ws.String()+"/state-versions",
		strings.Replace(sealedCreateBody(content), `"serial":4`, `"serial":5`, 1))
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)

	return rec
}

// create creates a state version with content and the bearer token.
func (e claimMergeEnv) create(t *testing.T, bearer, content string) createTestResource {
	t.Helper()

	return decodeCreateDoc(t, e.createAs(t, bearer, content)).Data
}

// put sends content to the upload path target with no Authorization header,
// and with a header and a query value that name a claim of another job.
func (e claimMergeEnv) put(t *testing.T, target, content string) *httptest.ResponseRecorder {
	t.Helper()
	req := uploadRequest(t, uploadPathOf(t, target)+"?claim=foreign", content)
	req.Header.Set("X-Claim-Id", "foreign")
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)

	return rec
}

// current returns the current state version of the workspace.
func (e claimMergeEnv) current(t *testing.T) workspace.StateVersionID {
	t.Helper()
	sv, err := e.svc.Current(t.Context(), e.ws)
	if err != nil {
		t.Fatalf("current: %v", err)
	}

	return sv.ID
}

// TestClaimMergeAdapter_HostileInput sends each hostile case straight to the
// TFE-compatible routes on a real store: the create carries the job token in
// the Authorization header, and each upload carries the capability only, with
// a header and a query value that name a claim of another job. Each case
// expects its status and code and no new state version.
func TestClaimMergeAdapter_HostileInput(t *testing.T) {
	t.Parallel()

	for _, tc := range []hostileUploadCase{
		{
			name: "upload for version A with the capability of version B",
			run: func(t *testing.T, e claimMergeEnv) *httptest.ResponseRecorder {
				t.Helper()
				a, b := e.create(t, "token-job-a", e.body("a")), e.create(t, "token-job", e.body("b"))
				return e.put(t, strings.Replace(a.Attributes.UploadURL, a.ID, b.ID, 1), e.body("a"))
			},
			status: http.StatusForbidden, code: "state-version.upload-denied", denied: "state-upload-capability",
		},
		{
			name: "malformed JSON",
			run: func(t *testing.T, e claimMergeEnv) *httptest.ResponseRecorder {
				t.Helper()
				bad := `{"version":4,"serial":5,`
				a := e.create(t, "token-job-a", bad)
				return e.put(t, a.Attributes.UploadURL, bad)
			},
			status: http.StatusUnprocessableEntity, code: "state-version.invalid", denied: "",
		},
		{
			name: "bad lineage",
			run: func(t *testing.T, e claimMergeEnv) *httptest.ResponseRecorder {
				t.Helper()
				bad := strings.Replace(e.body("a"), "seed-lineage", "other-lineage", 1)
				a := e.create(t, "token-job-a", bad)
				return e.put(t, a.Attributes.UploadURL, bad)
			},
			status: http.StatusLocked, code: "state-version.whole-unit-locked", denied: "tester",
		},
		{
			name: "capability of a claim-bound version used after the claim ended",
			run: func(t *testing.T, e claimMergeEnv) *httptest.ResponseRecorder {
				t.Helper()
				a := e.create(t, "token-job-a", e.body("a"))
				// The claim ends one second after the version was created, on
				// the clock of the stored version, not on the wall clock.
				stored, err := e.store.GetStateVersion(t.Context(), workspace.StateVersionID(a.ID))
				if err != nil {
					t.Fatalf("read the version: %v", err)
				}
				if _, err = e.registry.ReleaseByJob(t.Context(), e.fence, "job-a", stored.CreatedAt.Add(time.Second)); err != nil {
					t.Fatalf("end the claim: %v", err)
				}
				return e.put(t, a.Attributes.UploadURL, e.body("a"))
			},
			status: http.StatusConflict, code: "claim.ended", denied: "tester",
		},
		{
			name: "write with no job while runner claims are live",
			run: func(t *testing.T, e claimMergeEnv) *httptest.ResponseRecorder {
				t.Helper()
				a := e.create(t, "token-a", e.body("a"))
				return e.put(t, a.Attributes.UploadURL, e.body("a"))
			},
			status: http.StatusLocked, code: "state-version.whole-unit-locked", denied: "tester",
		},
		{
			name: "upload outside the claim of its job",
			run: func(t *testing.T, e claimMergeEnv) *httptest.ResponseRecorder {
				t.Helper()
				// The job token of job-b creates a version that changes the
				// address of the claim of job-a. The header and the query
				// value name another claim; neither selects one.
				b := e.create(t, "token-job", e.body("a"))
				return e.put(t, b.Attributes.UploadURL, e.body("a"))
			},
			status: http.StatusUnprocessableEntity, code: "state-version.invalid", denied: "tester",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkHostileUpload(t, tc)
		})
	}
}

// hostileUploadCase is one case of TestClaimMergeAdapter_HostileInput.
type hostileUploadCase struct {
	name string
	// run sends the hostile requests and returns the last answer.
	run    func(t *testing.T, e claimMergeEnv) *httptest.ResponseRecorder
	status int
	code   string
	// denied is the subject of the one denial entry that the case writes.
	// Empty means that the case writes no denial entry.
	denied string
}

// checkHostileUpload runs tc on a new environment and checks the answer, the
// denial entries and that the current version did not change.
func checkHostileUpload(t *testing.T, tc hostileUploadCase) {
	t.Helper()
	e := newClaimMergeEnv(t)
	before := e.current(t)
	deniedBefore := len(deniedEntriesWithReason(e.entries, ""))
	rec := tc.run(t, e)
	if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
		t.Fatalf("answer = %d %s, want %d %s", rec.Code, rec.Body, tc.status, tc.code)
	}
	checkCaseDenials(t, deniedSince(e.entries, deniedBefore), tc.denied)
	if got := e.current(t); got != before {
		t.Fatalf("current = %s, want the unchanged version %s", got, before)
	}
}

// checkCaseDenials checks that denied holds one unit:write denial of subject
// with a reason, or no entry for an empty subject.
func checkCaseDenials(t *testing.T, denied []audit.Entry, subject string) {
	t.Helper()
	if subject == "" {
		if len(denied) != 0 {
			t.Fatalf("denials = %+v, want none", denied)
		}
		return
	}
	if len(denied) != 1 || denied[0].Subject != subject ||
		denied[0].Action != string(identity.ActionUnitWrite) || denied[0].Reason == "" {
		t.Fatalf("denials = %+v, want one unit:write denial of %s", denied, subject)
	}
}

// TestClaimMergeAdapter_MergesAndRefusesReplay merges the uploads of the two
// claims of a workspace through the routes, with a header and a query value
// that name a claim of another job, and refuses a replay of a finalized
// capability with changed content. The job reads its claim base, not the
// latest version.
func TestClaimMergeAdapter_MergesAndRefusesReplay(t *testing.T) {
	t.Parallel()
	e := newClaimMergeEnv(t)
	a, b := e.create(t, "token-job-a", e.body("a")), e.create(t, "token-job", e.body("b"))
	expect := func(rec *httptest.ResponseRecorder, status int) {
		t.Helper()
		if rec.Code != status {
			t.Fatalf("upload = %d, want %d: %s", rec.Code, status, rec.Body)
		}
	}
	expect(e.put(t, a.Attributes.UploadURL, e.body("a")), http.StatusOK)
	merged := e.current(t)
	expect(e.put(t, a.Attributes.UploadURL, e.body("b")), http.StatusForbidden)
	if got := e.current(t); got != merged {
		t.Fatalf("replay changed the current version to %s", got)
	}
	currentReq := authenticatedGet(t, "/api/v2/workspaces/"+e.ws.String()+"/current-state-version")
	currentReq.Header.Set("Authorization", "Bearer token-job")
	current := httptest.NewRecorder()
	e.handler.ServeHTTP(current, currentReq)
	if got := decodeStateDoc(t, current).Data.ID; got != e.base.ID {
		t.Fatalf("job base = %s, want %s", got, e.base.ID)
	}
	expect(e.put(t, b.Attributes.UploadURL, e.body("b")), http.StatusOK)
	checkMergedInstances(t, e.svc, e.ws)
}

func checkMergedInstances(t *testing.T, svc *workspace.Service, id workspace.ID) {
	t.Helper()
	ctx := t.Context()
	latest, err := svc.Current(ctx, id)
	if err != nil || latest.Serial != 6 {
		t.Fatalf("serial = %d, error = %v", latest.Serial, err)
	}

	stream, openErr := svc.Open(ctx, latest)
	if openErr != nil {
		t.Fatal(openErr)
	}
	data, readErr := io.ReadAll(stream)
	if closeErr := stream.Close(); closeErr != nil || readErr != nil {
		t.Fatalf("read: %v, close: %v", readErr, closeErr)
	}
	for _, name := range []string{"a", "b"} {
		if !strings.Contains(string(data), `"name":"`+name+`"`) {
			t.Fatalf("missing instance %s", name)
		}
	}
}

// serverAudit is a memAuditStore that also takes installation entries.
type serverAudit struct{ memAuditStore }

// AppendServer implements the installation append of the audit store.
func (s *serverAudit) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	var f namespace.Fence
	f.Namespace = audit.ServerScope
	return s.Append(ctx, f, e)
}

// TestUploadRoute_CapabilityDenialAuditFailsClosed sends a malformed and a
// mismatched capability to the upload route while the audit store fails.
// Each answers 500: no capability refusal goes unrecorded. The test fails
// when the upload route answers the refusal without its entry.
func TestUploadRoute_CapabilityDenialAuditFailsClosed(t *testing.T) {
	t.Parallel()
	for _, target := range []string{
		"/api/v2/state-uploads/sv-test123/malformed",
		"/api/v2/state-uploads/sv-test123/" + strings.Repeat("A", 43),
	} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			store := &serverAudit{memAuditStore{entries: nil, err: errAuditBoom, mu: sync.Mutex{}}}
			rec := httptest.NewRecorder()
			newCheckDeniedHandler(t, store).ServeHTTP(rec, uploadRequest(t, target, "state"))
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("refused capability with a lost entry answers %d, want 500: %s", rec.Code, rec.Body)
			}
		})
	}
}

// checkDeniedWorkspaces refuses every upload capability.
type checkDeniedWorkspaces struct{ stubWorkspaces }

// CheckUpload refuses the capability.
func (checkDeniedWorkspaces) CheckUpload(
	_ context.Context, id workspace.StateVersionID, _ token.Token,
) (namespace.Name, error) {
	return "", fmt.Errorf("%w: wrong capability for state version %s", workspace.ErrUploadDenied, id)
}

// newCheckDeniedHandler returns a handler whose service refuses every upload
// capability, with the audit store store.
func newCheckDeniedHandler(t *testing.T, store audit.Store) *tfe.Handler {
	t.Helper()
	service := checkDeniedWorkspaces{stubWorkspaces{}}
	handler, err := tfe.NewHandler(tfe.Config{
		Registry:       nil,
		Authenticator:  tokenAuthenticator{},
		Authorizer:     allowAll(),
		AddressGate:    nil,
		Logger:         slog.New(slog.DiscardHandler),
		Namespaces:     newTestNamespaces(t),
		Workspaces:     service,
		OutputChecker:  newTestOutputChecker(t, allowAll(), service),
		BaseURL:        baseurl.Resolver{},
		Audit:          store,
		Gate:           nil,
		MaxStateBytes:  0,
		OnAuditFailure: nil,
		DenialLimiter:  nil,
		Sessions:       nil,
		SessionPolicy:  nil,
		StateGuard:     stategate.Off("the test keeps no gates"),
		Placer:         testPlacer(),
		Pools:          nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return handler
}

// deniedSince returns the denial entries of entries after the first n.
func deniedSince(entries *testAudit, n int) []audit.Entry {
	all := deniedEntriesWithReason(entries, "")
	out := make([]audit.Entry, 0, len(all))
	for i := n; i < len(all); i++ {
		out = append(out, all[i])
	}

	return out
}
