package tfe_test

import (
	"context"
	"encoding/json"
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
	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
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

// checkUnsavedStateSteps checks that the answer names each step to save the state of
// an apply. A refused state is in no stored version, and the workspace stays locked.
func checkUnsavedStateSteps(t *testing.T, body string) {
	t.Helper()
	for _, step := range []string{"keep errored.tfstate", "tofu force-unlock", "tofu import"} {
		if !strings.Contains(body, step) {
			t.Fatalf("the answer does not name the step %q: %s", step, body)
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
			if tc.status == http.StatusConflict {
				checkUnsavedStateSteps(t, rec.Body.String())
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
	blobs    *fs.Store
	registry *workspace.ClaimRegistry
	entries  *testAudit
	fence    namespace.Fence
	ws       workspace.ID
	base     createTestResource
	baseBody string
}

func newClaimMergeEnv(t *testing.T) claimMergeEnv {
	t.Helper()

	return newClaimEnv(t, claimplantest.Managed, "a", "b")
}

// newClaimEnv is newClaimMergeEnv with the plans that the registry reads and
// one accepted claim for each name: job-<name> on aws_instance.<name>.
func newClaimEnv(t *testing.T, plans claimplantest.Plans, names ...string) claimMergeEnv {
	t.Helper()
	ctx := t.Context()
	store := sealedTestStore(t)
	namespaces := sealedTestNamespaces(t, store)
	blobs := sealedTestBlobs(t)
	svc := sealedTestWorkspaces(t, store, namespaces, sealedTestSecrets(t, store, namespaces), blobs)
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
			Workspaces:    store,
			Versions:      store,
			Deleted:       nil,
			Manual:        nil,
			Plans:         plans,
			CheckApplyJob: anyApplyJob,
			Store:         store,
			Clock:         nil,
			Now:           time.Now,
			Lease:         0,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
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
		handler: handler, svc: svc, store: store, blobs: blobs, registry: registry, entries: entries, fence: ns.Fence(),
		ws: ws.ID, base: base, baseBody: baseBody,
	}
}

// body returns a state of serial 5 on the base that adds the instance
// aws_instance.<name>, with a sensitive attribute.
func (e claimMergeEnv) body(name string) string {
	return strings.Replace(
		strings.Replace(e.baseBody, `"serial":4`, `"serial":5`, 1),
		`"resources":[]`,
		`"resources":[{"mode":"managed","type":"aws_instance","name":"`+name+`","provider":"aws","instances":[{"attributes":{"id":"`+name+`","input":"sensitive-test-`+name+`"},"sensitive_attributes":[[{"type":"get_attr","value":"input"}]]}]}]`,
		1,
	)
}

// createAs sends the create of a state version with content and the bearer
// token bearer, and returns the answer. The create declares serial 6 for content
// of serial 6, and serial 5 for all other content.
func (e claimMergeEnv) createAs(t *testing.T, bearer, content string) *httptest.ResponseRecorder {
	t.Helper()
	e.lockFor(t, map[string]string{"token-job": "job-b", "token-job-a": "job-a"}[bearer])
	serial := `"serial":5`
	if strings.Contains(content, `"serial":6`) {
		serial = `"serial":6`
	}
	req := createStateRequest(t, "/api/v2/workspaces/"+e.ws.String()+"/state-versions",
		strings.Replace(sealedCreateBody(content), `"serial":4`, serial, 1))
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)

	return rec
}

// lockFor gives the lock of the workspace to the job jobID, or to the person for an
// empty ID. A job writes only under the lock that it took.
func (e claimMergeEnv) lockFor(t *testing.T, jobID string) {
	t.Helper()

	w, err := e.store.GetWorkspaceByID(t.Context(), e.ws)
	if err != nil {
		t.Fatalf("read the workspace: %v", err)
	}

	w.Revision++
	w.Lock.JobID = jobID

	if err = e.store.SaveWorkspace(t.Context(), w, e.fence); err != nil {
		t.Fatalf("give the lock to the job %q: %v", jobID, err)
	}
}

// create creates a state version with content and the job token bearer, under the
// lock of its job. Then it gives the lock back to the person, so that a second job
// can declare too and the merge is the only check of the upload.
func (e claimMergeEnv) create(t *testing.T, bearer, content string) createTestResource {
	t.Helper()

	job := map[string]string{"token-job-a": "job-a", "token-job": "job-b"}[bearer]

	e.relock(t, "", job)
	created := decodeCreateDoc(t, e.createAs(t, bearer, content)).Data
	e.relock(t, job, "")

	return created
}

// relock releases the lock of the job from, and takes it for the job to. An empty
// job is the person tester.
func (e claimMergeEnv) relock(t *testing.T, from, to string) {
	t.Helper()

	if _, err := e.svc.Unlock(workspace.WithJob(t.Context(), from), e.ws, "tester"); err != nil {
		t.Fatalf("release the lock of %q: %v", from, err)
	}

	// An upload must run under the lock of its declare, so each lock has the same ID.
	request := workspace.LockRequest{
		Holder: "tester", Reason: "apply", LockID: "5a1f2c3d-0000-4000-8000-000000000001", JobID: to,
	}
	if _, err := e.svc.LockWithIDForJob(t.Context(), e.ws, request); err != nil {
		t.Fatalf("lock for %q: %v", to, err)
	}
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
				if _, err = e.registry.ReleaseByJob(t.Context(), e.fence, "job-a", workspace.ClaimEndedByJob, stored.CreatedAt.Add(time.Second)); err != nil {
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
	expired := e.create(t, "token-job-a", e.body("a"))
	expect := func(rec *httptest.ResponseRecorder, status int) {
		t.Helper()
		if rec.Code != status {
			t.Fatalf("upload = %d, want %d: %s", rec.Code, status, rec.Body)
		}
	}
	expect(e.put(t, strings.Replace(a.Attributes.UploadURL, a.ID, b.ID, 1), e.body("a")), http.StatusForbidden)
	checkDeniedUpload(t, e.entries, "state-upload-capability", "", "")
	checkRefusedMerge(t, e.store, e.fence, a.ID, e.base.ID)
	expect(e.put(t, a.Attributes.UploadURL, e.body("a")), http.StatusOK)
	merged := e.current(t)
	expect(e.put(t, a.Attributes.UploadURL, e.body("b")), http.StatusForbidden)
	if got := e.current(t); got != merged {
		t.Fatalf("replay changed the current version to %s", got)
	}
	checkDeniedUpload(t, e.entries, "tester", "job-a", a.ID)
	checkEndedClaim(t, e.svc, e.ws, func(at time.Time) {
		n, releaseErr := e.registry.ReleaseByJob(t.Context(), e.fence, "job-a", workspace.ClaimEndedByJob, at)
		if releaseErr != nil || n != 1 {
			t.Fatalf("release = %d, %v", n, releaseErr)
		}
		expect(e.put(t, expired.Attributes.UploadURL, e.body("a")), http.StatusConflict)
	})
	currentReq := authenticatedGet(t, "/api/v2/workspaces/"+e.ws.String()+"/current-state-version")
	currentReq.Header.Set("Authorization", "Bearer token-job")
	current := httptest.NewRecorder()
	e.handler.ServeHTTP(current, currentReq)
	if got := decodeStateDoc(t, current).Data.ID; got != e.base.ID {
		t.Fatalf("job base = %s, want %s", got, e.base.ID)
	}
	expect(e.put(t, b.Attributes.UploadURL, e.body("b")), http.StatusOK)
	checkMergedInstances(t, e.svc, e.ws)
	ws, err := e.svc.GetByID(t.Context(), e.ws)
	if err != nil {
		t.Fatal(err)
	}
	checkMergedSealing(t, sealedTestEnv{handler: e.handler, store: e.store, blobs: e.blobs, ws: ws}, b.ID)
	checkMergeHistory(t, e.store, e.ws.String(), a.ID, e.base.ID)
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
		if !strings.Contains(string(data), `"name":"`+name+`"`) ||
			!strings.Contains(string(data), "sensitive-test-"+name) {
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
) (workspace.UploadOwner, error) {
	return workspace.UploadOwner{}, fmt.Errorf(
		"%w: wrong capability for state version %s",
		workspace.ErrUploadDenied,
		id,
	)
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

func checkMergeHistory(t *testing.T, store *sqlite.Store, id, first, base string) {
	t.Helper()
	ctx := t.Context()
	versions, err := store.VersionHistory(ctx, "acme", id, time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(versions) != 3 {
		t.Fatalf("history = %+v, error %v", versions, err)
	}
	if versions[0].ParentVersionID != first || versions[1].ParentVersionID != base || versions[2].ClaimID != "" {
		t.Fatalf("parents = %+v", versions)
	}
	listing, err := store.List(ctx, "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range versions[:2] {
		if v.BaseVersionID != base || v.ClaimID == "" || v.JobID == "" || v.ClaimID == versions[1-i].ClaimID {
			t.Fatalf("claim = %+v", v)
		}
		checkMergeEntry(t, listing, v)
	}
}

func checkMergeEntry(t *testing.T, listing audit.Listing, v inventory.VersionRecord) {
	t.Helper()
	count := 0
	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Version == v.VersionID && e.JobID == v.JobID && e.Reason == "merged" && e.Outcome == audit.OutcomeSuccess {
			count++
			fields := map[string]string{}
			for _, c := range e.Changes {
				fields[c.Key] = c.New
			}
			if fields["claimID"] != v.ClaimID || fields["baseVersionID"] != v.BaseVersionID ||
				fields["parentVersionID"] != v.ParentVersionID {
				t.Fatalf("audit changes = %v", fields)
			}
		}
	}
	if count != 1 {
		t.Fatalf("version %s has %d audit entries", v.VersionID, count)
	}
}

// A missing audit time invalidates the entry after the version write. The
// pending version and its capability must still work for the real upload.
func checkRefusedMerge(t *testing.T, store *sqlite.Store, fence namespace.Fence, id, base string) {
	t.Helper()
	ctx := t.Context()
	sv, err := store.GetStateVersion(ctx, workspace.StateVersionID(id))
	if err != nil {
		t.Fatal(err)
	}
	claims, err := store.ListClaims(ctx, sv.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	var claimID string
	for i := range claims {
		if claims[i].JobID == sv.Origin.Job {
			claimID = claims[i].ID
		}
	}
	sv.ClientEncrypted = workspace.NewClientEncrypted(false)
	sv.FinalizedAt = sv.CreatedAt.Add(time.Second)
	sv.Status = workspace.StatusFinalized
	commit := workspace.ClaimFinalize{
		Expect: workspace.StateVersionID(base), ClaimID: claimID, Now: time.Time{}, Addresses: nil, AllAddresses: false,
	}
	if err = store.FinalizeStateVersionForClaim(ctx, sv, fence, commit); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("invalid audit = %v", err)
	}
	sv.Sealed = false
	commit.Now = sv.FinalizedAt
	if err = store.FinalizeStateVersionForClaim(ctx, sv, fence, commit); !errors.Is(err, workspace.ErrSealedContent) {
		t.Fatalf("unsealed = %v", err)
	}
	stored, err := store.GetStateVersion(ctx, sv.ID)
	if err != nil || stored.Status != workspace.StatusPending {
		t.Fatalf("version status = %s, error %v", stored.Status, err)
	}
}

func checkMergedSealing(t *testing.T, env sealedTestEnv, id string) {
	t.Helper()
	assertUploadedBlobSealed(t, env, id, "sensitive-test-")
	for i, name := range []string{"a", "b"} {
		req := authenticatedGet(t, "/api/v2/state-versions/"+id+"/resources/aws_instance."+name)
		req.Header.Set("Authorization", "Bearer token-a")
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "sensitive-test-") {
			t.Fatalf("unsafe or unavailable resource %s, status %d", name, rec.Code)
		}
		var doc detailTestDoc
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || len(doc.Data.Attributes.Instances) != 1 {
			t.Fatalf("invalid detail for %s", name)
		}
		checkDetailMarkerPath(
			t,
			doc.Data.Attributes.Instances[0].Attributes,
			"input",
			fmt.Sprintf("/resources/%d/instances/0/attributes/input", i),
		)
	}
}

func checkDeniedUpload(t *testing.T, records *testAudit, subject, job, version string) {
	t.Helper()
	listing, err := records.List(t.Context(), "acme", audit.Page{Size: 0, Before: 0})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Subject == subject && e.JobID == job && e.Version == version && e.Reason != "" &&
			e.Action == string(identity.ActionUnitWrite) && e.Outcome == audit.OutcomeDenied {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("got %d refusal records for %s", count, subject)
	}
}

func checkEndedClaim(t *testing.T, svc *workspace.Service, id workspace.ID, releaseAndSend func(time.Time)) {
	t.Helper()
	before, err := svc.Current(t.Context(), id)
	if err != nil || before.Serial != 5 {
		t.Fatal("missing first merge")
	}
	releaseAndSend(before.CreatedAt.Add(time.Second))
	after, err := svc.Current(t.Context(), id)
	if err != nil || after.ID != before.ID {
		t.Fatal("ended claim changed state")
	}
}

// anyApplyJob lets each job register a claim.
func anyApplyJob(context.Context, string, workspace.ID) error { return nil }
