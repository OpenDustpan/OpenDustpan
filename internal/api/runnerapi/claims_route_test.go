package runnerapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/holdername"
	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// allowAllAuthorizer authorizes every action. Claims tests use it so the
// credential and registry behavior, not the role table, is under test.
type allowAllAuthorizer struct{}

func (allowAllAuthorizer) Authorize(
	_ context.Context, _ identity.Principal, _ identity.Action, _ identity.Object,
) error {
	return nil
}

func (allowAllAuthorizer) ScopeExact() bool { return false }

func (allowAllAuthorizer) ListObjects(
	_ context.Context, _ identity.Principal, _ identity.Action,
) (identity.Scope, error) {
	return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}, nil
}

// AuthorizeStartupRead implements jobcancel.JobAuthorizer.
func (allowAllAuthorizer) AuthorizeStartupRead(
	context.Context, identity.Principal, namespace.Name,
) (string, error) {
	return "", nil
}

// JobOrganization implements jobcancel.JobAuthorizer.
func (allowAllAuthorizer) JobOrganization(context.Context, identity.Principal) (namespace.Name, string, error) {
	return "acme", "", nil
}

// denyJobReadAuthorizer allows every action but job:read, for the refusal
// read test: the caller may read the workspace and may not read its jobs.
type denyJobReadAuthorizer struct{}

func (denyJobReadAuthorizer) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if action == identity.ActionJobRead {
		return &identity.DeniedError{Subject: p.Subject, Action: action, Object: obj}
	}

	return nil
}

func (denyJobReadAuthorizer) ScopeExact() bool { return false }

func (denyJobReadAuthorizer) ListObjects(
	_ context.Context, _ identity.Principal, _ identity.Action,
) (identity.Scope, error) {
	return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}, nil
}

// denyAllAuthorizer denies every action with a denial that names the
// action and the object.
type denyAllAuthorizer struct{}

func (denyAllAuthorizer) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	return &identity.DeniedError{Subject: p.Subject, Action: action, Object: obj}
}

func (denyAllAuthorizer) ScopeExact() bool { return false }

func (denyAllAuthorizer) ListObjects(
	_ context.Context, _ identity.Principal, _ identity.Action,
) (identity.Scope, error) {
	return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}, nil
}

// fakeJobTokenStore is a jobtoken.Store that serves canned matches by
// digest. Issue is a no-op: claims tests mint matches directly.
type fakeJobTokenStore struct {
	matches map[jobtoken.Digest]jobtoken.Match
}

func (f *fakeJobTokenStore) Issue(
	_ context.Context, _ jobtoken.Token, _ namespace.Fence, _ audit.Entry,
) error {
	return nil
}

func (f *fakeJobTokenStore) GetByDigest(
	_ context.Context, d jobtoken.Digest,
) (jobtoken.Match, error) {
	m, ok := f.matches[d]
	if !ok {
		return jobtoken.Match{}, jobtoken.ErrNotFound
	}

	return m, nil
}

// testClaimWorkspaces is a ClaimWorkspaces fake.
type testClaimWorkspaces struct {
	spaces map[workspace.ID]workspace.Workspace
}

func (f *testClaimWorkspaces) GetWorkspaceByID(
	_ context.Context, id workspace.ID,
) (workspace.Workspace, error) {
	w, ok := f.spaces[id]
	if !ok {
		return workspace.Workspace{}, workspace.ErrNotFound
	}

	return w, nil
}

// testVersionKey keys a version by namespace, workspace and ID.
type testVersionKey struct {
	ns namespace.Name
	ws workspace.ID
	id workspace.StateVersionID
}

// testClaimVersions is a ClaimVersions fake.
type testClaimVersions struct {
	versions map[testVersionKey]workspace.StateVersion
}

func (f *testClaimVersions) GetWorkspaceStateVersion(
	_ context.Context, ns namespace.Name, ws workspace.ID, id workspace.StateVersionID,
) (workspace.StateVersion, error) {
	sv, ok := f.versions[testVersionKey{ns: ns, ws: ws, id: id}]
	if !ok {
		return workspace.StateVersion{}, workspace.ErrStateVersionNotFound
	}

	return sv, nil
}

// baseVersion returns a finalized base state version with every field
// set explicitly.
func baseVersion(id workspace.StateVersionID, ws workspace.ID) workspace.StateVersion {
	return workspace.StateVersion{
		CreatedAt:       time.Time{},
		FinalizedAt:     time.Time{},
		UploadExpiresAt: time.Time{},
		Upload:          token.Digest{},
		Holder:          "",
		LockID:          "",
		ID:              id,
		Workspace:       ws,
		Lineage:         "",
		Status:          workspace.StatusFinalized,
		Content:         "",
		Outputs:         nil,
		MD5:             [16]byte{},
		Serial:          0,
		Size:            0,
		Force:           false,
		UnlockedWrite:   false,
		Sealed:          false,
		ClientEncrypted: workspace.ClientEncryptedUnknown,
		SensitiveMarks:  nil,
		RestoredFrom:    "",
		FenceBy:         "",
		Origin:          identity.StateOrigin{Job: "", Commit: ""},
		Received:        workspace.UploadReceipt{MD5: [16]byte{}, Size: 0},
	}
}

// testClaimDeleted is a ClaimDeleted fake.
type testClaimDeleted struct {
	deleted map[workspace.ID]bool
}

func (f *testClaimDeleted) DeletedWorkspace(_ context.Context, id workspace.ID) (workspace.Workspace, bool, error) {
	var gone workspace.Workspace

	gone.ID = id
	gone.Ref = workspace.Ref{Namespace: "acme", Name: "network"}

	return gone, f.deleted[id], nil
}

// claimDoc is one claim of a register or list answer.
type claimDoc struct {
	ID          string   `json:"id"`
	WorkspaceID string   `json:"workspaceID"`
	Base        string   `json:"base"`
	Addresses   []string `json:"addresses"`
	Principal   string   `json:"principal"`
	JobID       string   `json:"jobID"`
	Trigger     string   `json:"trigger"`
	State       string   `json:"state"`
	Blocker     string   `json:"blockerID"`
	Overlap     string   `json:"overlapAddress"`
	StrictCase  string   `json:"strictCase"`
	RefusalCase string   `json:"refusalCase"`
	PlanID      string   `json:"planID"`
	StartedAt   string   `json:"startedAt"`
	EndedAt     string   `json:"endedAt"`
	LeaseEndsAt string   `json:"leaseEndsAt"`
	RenewedAt   string   `json:"renewedAt"`
}

// claimListDoc is a list answer.
type claimListDoc struct {
	Claims []claimDoc `json:"claims"`
}

// claimErrorDoc is a refusal answer.
type claimErrorDoc struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// claimWorld is the fixture of the claims route tests: one workspace,
// one base version and the tokens of two jobs on it.
type claimWorld struct {
	// applies is the reader of jobs of the registry.
	applies *worldApplyJobs

	env     *env
	wsID    string
	base    string
	unit    identity.Object
	secret  map[string]string
	tokens  *fakeJobTokenStore
	deleted *testClaimDeleted
	spaces  *testClaimWorkspaces
	// clock is the clock of the claim registry, in Unix milliseconds.
	clock *atomic.Int64
	// registry is the claim registry of the world.
	registry *workspace.ClaimRegistry
	// store keeps the claims and their audit entries.
	store *workspace.MemoryClaimStore
	// plans is the plan reader of the registry.
	plans *worldPlans
}

// liveTokenMatch returns a live job token match for job jobID on unit.
func liveTokenMatch(now time.Time, secret jobtoken.Secret, jobID string, unit identity.Object) jobtoken.Match {
	tok := jobtoken.Token{
		Digest:         jobtoken.DigestOf(secret),
		StarterID:      "prn-ada",
		JobID:          job.ID(jobID),
		Namespace:      unit.Namespace(),
		Unit:           unit,
		ClaimOperation: "op-1",
		ClaimToken:     7,
		ExpiresAt:      now.Add(time.Hour),
		CreatedAt:      now,
	}

	return jobtoken.Match{
		Token: tok,
		Claim: jobtoken.Claim{
			OperationState:    durable.StateRunning,
			LeaseEndsAt:       now.Add(time.Hour),
			JobID:             job.ID(jobID),
			JobState:          job.StateRunning,
			JobStateChangedAt: now,
			JobOperation:      "op-1",
			JobUnitID:         unit.UnitID(),
			JobStarterID:      "prn-ada",
			Starter: identity.Principal{
				Subject:                "ada",
				DisplayName:            "ada",
				Admin:                  false,
				TokenID:                "",
				TokenExpiresAt:         time.Time{},
				TemporaryAdministrator: false,
				TemporaryExpiresAt:     time.Time{},
				Kind:                   identity.KindPerson,
				Credential:             identity.CredentialJobToken,
				JobID:                  jobID,
			},
			StarterRecordID:     "prn-ada",
			OperationClaimToken: 7,
			StarterEnabled:      true,
		},
	}
}

// chainAuthenticator signs in the administrator, and then each live job token, as
// the chain of the server does.
type chainAuthenticator struct {
	jobs *jobtoken.Service
}

func (c chainAuthenticator) AuthenticateToken(ctx context.Context, raw string) (identity.Principal, error) {
	if raw == adminToken {
		return adminAuthenticator{}.AuthenticateToken(ctx, raw)
	}

	return c.jobs.AuthenticateToken(ctx, raw)
}

// newClaimWorld opens an environment with a claim registry over fakes for
// workspaces and versions, a fake job token store, and the authorizer
// authz. The workspace ws-claims-1 lives in namespace acme with base
// version sv-base-1.
func newClaimWorld(t *testing.T, authz identity.Authorizer) *claimWorld {
	t.Helper()

	return newClaimWorldBlocking(t, authz, func(b runnerapi.JobBlocker) runnerapi.JobBlocker { return b })
}

// newClaimWorldBlocking opens the world of newClaimWorld with the job blocker
// that wrap returns for the real claimer.
func newClaimWorldBlocking(
	t *testing.T, authz identity.Authorizer, wrap func(runnerapi.JobBlocker) runnerapi.JobBlocker,
) *claimWorld {
	t.Helper()

	return newClaimWorldWith(t, authz, wrap, func(*runnerapi.Config) {})
}

// newClaimWorldWith opens the world of newClaimWorldBlocking and then lets
// tweak change the config of the handler.
func newClaimWorldWith(
	t *testing.T, authz identity.Authorizer, wrap func(runnerapi.JobBlocker) runnerapi.JobBlocker,
	tweak func(*runnerapi.Config),
) *claimWorld {
	t.Helper()

	return newClaimWorldStore(t, authz, wrap, tweak, func(s workspace.ClaimStore) workspace.ClaimStore { return s })
}

func newClaimWorldStore(
	t *testing.T, authz identity.Authorizer, wrap func(runnerapi.JobBlocker) runnerapi.JobBlocker,
	tweak func(*runnerapi.Config), decorate func(workspace.ClaimStore) workspace.ClaimStore,
) *claimWorld {
	t.Helper()

	now := time.UnixMilli(1_700_000_000_000).UTC()
	nsName := namespace.Name("acme")
	wsID := workspace.ID("ws-claims-1")
	base := workspace.StateVersionID("sv-base-1")

	spaces := &testClaimWorkspaces{spaces: map[workspace.ID]workspace.Workspace{
		wsID: {
			ID:           wsID,
			NamespaceID:  namespace.ID("ns-acme"),
			CreatedAt:    now,
			UpdatedAt:    now,
			Lock:         workspace.Lock{TokenID: "", JobID: "", LockedAt: time.Time{}, ID: "", Holder: "", Reason: ""},
			LastRelease:  workspace.NoRelease(),
			InCollection: false,
			Overrides:    namespace.Overrides{Forced: false, Unlocked: false},
			Origin:       identity.StateOrigin{Job: "", Commit: ""},
			Ref:          workspace.Ref{Namespace: nsName, Name: "network"},
			Revision:     1,
		},
	}}
	versions := &testClaimVersions{versions: map[testVersionKey]workspace.StateVersion{
		{ns: nsName, ws: wsID, id: base}: baseVersion(base, wsID),
	}}
	deleted := &testClaimDeleted{deleted: map[workspace.ID]bool{}}

	unit, err := identity.UnitObject("opentofu", nsName, "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	unit = unit.WithUnitID(string(wsID))

	tokens := &fakeJobTokenStore{matches: make(map[jobtoken.Digest]jobtoken.Match)}
	secrets := make(map[string]string)

	// The job store holds no job-4: its live token is that of a job that the
	// server cannot read.
	for _, jobID := range []string{"job-1", "job-2", "job-3", "job-4"} {
		secret, secretErr := jobtoken.NewSecret()
		if secretErr != nil {
			t.Fatalf("new secret: %v", secretErr)
		}

		secrets[jobID] = secret.Reveal()
		tokens.matches[jobtoken.DigestOf(secret)] = liveTokenMatch(now, secret, jobID, unit)
	}

	clock := new(atomic.Int64)
	clock.Store(now.UnixMilli())

	store := workspace.NewMemoryClaimStore(spaces)
	store.SetCurrentVersions(func(context.Context, workspace.ID) workspace.StateVersionID { return base })

	plans := &worldPlans{mu: sync.Mutex{}, data: map[string]bool{}, gone: map[string]bool{}, down: map[string]bool{}}

	applies := new(worldApplyJobs)

	registry, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces:    spaces,
		Versions:      versions,
		Deleted:       deleted,
		Manual:        nil,
		Plans:         plans,
		CheckApplyJob: applies.CheckApplyJob,
		Store:         decorate(store),
		Clock:         nil,
		Now:           func() time.Time { return time.UnixMilli(clock.Load()).UTC() },
		Lease:         0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	tokenService := jobtoken.NewService(tokens, func() time.Time { return now })

	e := newEnvServing(t, openSQLite, func(s stores, opts *serveOptions) {
		opts.authz = authz
		opts.mutate = func(cfg *runnerapi.Config) {
			cfg.Claims = registry
			cfg.JobTokens = tokenService
			cfg.Authenticator = chainAuthenticator{jobs: tokenService}
			cfg.Jobs = s.jobs
			cfg.JobBlocker = wrap(job.NewClaimer(s.jobs, s.operations, s.namespaces, nil))

			records, ok := s.namespaces.(runnerapi.StarterRecords)
			if !ok {
				t.Fatal("the store keeps no records of principals")
			}

			cfg.Starters = records

			tweak(cfg)
		}
	})

	if err = e.store.units.CreateWorkspace(t.Context(), spaces.spaces[wsID], e.fence); err != nil {
		t.Fatalf("create the workspace of the jobs: %v", err)
	}

	for _, id := range []string{"job-1", "job-2", "job-3"} {
		dispatchOperation(t, e, job.ID(id), dispatchSpec{pool: "ci", unit: unit, operation: job.OperationApply})
	}

	return &claimWorld{
		env:      e,
		wsID:     string(wsID),
		base:     string(base),
		unit:     unit,
		secret:   secrets,
		tokens:   tokens,
		deleted:  deleted,
		spaces:   spaces,
		clock:    clock,
		registry: registry,
		store:    store,
		plans:    plans,
		applies:  applies,
	}
}

// call sends a claims route request with the Authorization header auth
// and returns the status and the raw body.
func (w *claimWorld) call(t *testing.T, method, path, auth string, body any) (int, []byte) {
	t.Helper()

	var reader io.Reader = http.NoBody

	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode body: %v", err)
		}

		reader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(t.Context(), method, w.env.server.URL+path, reader)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	req.Header.Set("Dustpan-Release", "0.4.0")

	if auth != "" {
		req.Header.Set("Authorization", auth)
	}

	status, raw := w.env.send(req)

	return status, raw
}

// tryCall sends a claims route request as call does, and returns an error
// instead of a failure of the test, so that a goroutine other than the test
// goroutine can send it. It does not record the answer headers.
func (w *claimWorld) tryCall(ctx context.Context, method, path, auth string, body any) (int, []byte, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, nil, fmt.Errorf("encode body: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, method, w.env.server.URL+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, fmt.Errorf("request: %w", err)
	}

	req.Header.Set("Dustpan-Release", "0.4.0")
	req.Header.Set("Authorization", auth)

	resp, err := w.env.server.Client().Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("send %s %s: %w", method, path, err)
	}

	out, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()

	if err = errors.Join(readErr, closeErr); err != nil {
		return 0, nil, fmt.Errorf("read body: %w", err)
	}

	return resp.StatusCode, out, nil
}

// decodeClaim decodes a register answer.
func decodeClaim(t *testing.T, raw []byte) claimDoc {
	t.Helper()

	var doc claimDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode claim %q: %v", raw, err)
	}

	return doc
}

// decodeClaimList decodes a list answer.
func decodeClaimList(t *testing.T, raw []byte) claimListDoc {
	t.Helper()

	var doc claimListDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode claims %q: %v", raw, err)
	}

	return doc
}

// decodeClaimError decodes a refusal answer.
func decodeClaimError(t *testing.T, raw []byte) claimErrorDoc {
	t.Helper()

	var doc claimErrorDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode refusal %q: %v", raw, err)
	}

	return doc
}

// claimPath returns the claims path of workspace id.
func claimPath(id string) string {
	return "/runner/v1/workspaces/" + id + "/claims"
}

// registerBody returns the register body for the base, addresses and job
// of the world.
func registerBody(w *claimWorld, jobID string, addresses ...string) map[string]any {
	return map[string]any{"base": w.base, "addresses": addresses, "jobID": jobID}
}

// bearer returns the bearer credential of the world's secret of jobID.
func (w *claimWorld) bearer(jobID string) string {
	return "Bearer " + w.secret[jobID]
}

// registerClaim registers one claim and fails the test on any error.
func (w *claimWorld) registerClaim(t *testing.T, jobID string, addresses ...string) claimDoc {
	t.Helper()

	status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer(jobID),
		registerBody(w, jobID, addresses...))
	if status != http.StatusCreated {
		t.Fatalf("register = %d %s, want 201", status, raw)
	}

	return decodeClaim(t, raw)
}

// checkAccepted proves that doc is an accepted claim of the world.
func checkAccepted(t *testing.T, w *claimWorld, name string, doc claimDoc) {
	t.Helper()

	if doc.State != "accepted" {
		t.Errorf("%s claim state = %q, want accepted", name, doc.State)
	}

	if doc.Base != w.base {
		t.Errorf("%s claim base = %q, want %s", name, doc.Base, w.base)
	}

	// The world reads with job tokens, so each answer names the job of the claim
	// and not the person ada, who started it.
	if doc.JobID == "" || doc.Principal != doc.JobID {
		t.Errorf("%s claim principal = %q, want the job %q", name, doc.Principal, doc.JobID)
	}

	if doc.StartedAt == "" {
		t.Errorf("%s claim has no start time", name)
	}

	if doc.EndedAt != "" {
		t.Errorf("%s claim has an end time while accepted", name)
	}
}

// TestClaimRoutesDeclareActions proves that the two claim routes declare
// unit:claim-register for POST and unit:read for GET.
func TestClaimRoutesDeclareActions(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})

	seen := map[string]identity.Action{}

	for i := range w.env.handler.Routes() {
		route := &w.env.handler.Routes()[i]

		if route.Path == runnerapi.PathWorkspaceClaimRenew {
			if len(route.Actions) != 1 || route.Actions[0] != identity.ActionUnitClaimRegister {
				t.Errorf("POST renew declares %v, want unit:claim-register", route.Actions)
			}

			continue
		}

		if route.Path != runnerapi.PathWorkspaceClaims {
			continue
		}

		if len(route.Actions) != 1 {
			t.Fatalf("route %s %s declares %v, want one action", route.Method, route.Path, route.Actions)
		}

		seen[route.Method] = route.Actions[0]
	}

	if seen[http.MethodPost] != identity.ActionUnitClaimRegister {
		t.Errorf("POST claims declares %q, want unit:claim-register", seen[http.MethodPost])
	}

	if seen[http.MethodGet] != identity.ActionUnitRead {
		t.Errorf("GET claims declares %q, want unit:read", seen[http.MethodGet])
	}
}

// TestClaimMissingActionDenied proves that a caller without
// unit:claim-register gets 404, the answer of a workspace that does not exist
// and not a 403 that says the workspace exists, and the server stores no
// claim.
func TestClaimMissingActionDenied(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, denyAllAuthorizer{})

	status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
		registerBody(w, "job-1", "aws_instance.a"))

	if status != http.StatusNotFound {
		t.Fatalf("register without the action = %d %s, want 404", status, raw)
	}

	refused := decodeClaimError(t, raw)

	if refused.Code != "not-found" {
		t.Errorf("code = %q, want not-found", refused.Code)
	}

	// The answer of a missing workspace and the answer of a caller without the
	// action are the same: it names no action and no object.
	missing, missingRaw := w.call(t, http.MethodPost, claimPath("ws-missing"), w.bearer("job-1"),
		registerBody(w, "job-1", "aws_instance.a"))
	if missing != http.StatusNotFound || decodeClaimError(t, missingRaw) != refused {
		t.Errorf("missing workspace = %d %s, want the answer %+v", missing, missingRaw, refused)
	}

	for _, leak := range []string{"unit:claim-register", "opentofu:acme/network", "network"} {
		if strings.Contains(refused.Message, leak) {
			t.Errorf("message %q names %q", refused.Message, leak)
		}
	}
}

// TestClaimListShowsBothAccepted proves that after two disjoint
// registrations, the list shows both claims with state accepted, base,
// address set, principal, start time and no end time.
func TestClaimListShowsBothAccepted(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})

	first := w.registerClaim(t, "job-1", "aws_instance.a")
	second := w.registerClaim(t, "job-2", "aws_instance.b")

	checkAccepted(t, w, "first", first)
	checkAccepted(t, w, "second", second)

	if first.ID == second.ID {
		t.Errorf("both claims share ID %v", first.ID)
	}

	status, raw := w.call(t, http.MethodGet, claimPath(w.wsID), w.bearer("job-1"), nil)
	if status != http.StatusOK {
		t.Fatalf("list = %d %s, want 200", status, raw)
	}

	listed := decodeClaimList(t, raw)

	if len(listed.Claims) != 2 {
		t.Fatalf("list holds %d claims, want 2", len(listed.Claims))
	}

	seen := map[string]bool{}

	for _, entry := range listed.Claims {
		checkAccepted(t, w, entry.ID, entry)
		seen[entry.ID] = true

		if len(entry.Addresses) == 0 {
			t.Errorf("list entry %s has no addresses", entry.ID)
		}
	}

	for _, id := range []string{first.ID, second.ID} {
		if !seen[id] {
			t.Errorf("list misses claim %s", id)
		}
	}
}

// TestClaimLocalWrapperAccepted proves that the local wrapper registers a
// disjoint non-replace claim with its access token and no runner job ID.
func TestClaimLocalWrapperAccepted(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})

	status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), "token "+adminToken,
		map[string]any{"base": w.base, "addresses": []string{"aws_instance.a"}})
	if status != http.StatusCreated {
		t.Fatalf("register as local wrapper = %d %s, want 201", status, raw)
	}

	doc := decodeClaim(t, raw)

	if doc.JobID != "" {
		t.Errorf("wrapper claim has job ID %q, want none", doc.JobID)
	}

	if doc.Principal != "ada" {
		t.Errorf("wrapper claim principal = %q, want ada", doc.Principal)
	}
}

// TestClaimListNamesNoPersonToAJob lists the claim of a person and the claim of a
// job that the same person started. A job token gets a neutral word and the job. An
// access token gets the person for both.
func TestClaimListNamesNoPersonToAJob(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	w.registerClaim(t, "job-1", "aws_instance.a")

	status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), "token "+adminToken,
		map[string]any{"base": w.base, "addresses": []string{"aws_instance.b"}})
	if status != http.StatusCreated {
		t.Fatalf("register as the person = %d %s, want 201", status, raw)
	}

	for _, tc := range []struct {
		name, auth string
		want       []string
	}{
		{"job token", w.bearer("job-2"), []string{holdername.Other, "job-1"}},
		{"access token", "token " + adminToken, []string{"ada", "ada"}},
	} {
		status, raw := w.call(t, http.MethodGet, claimPath(w.wsID), tc.auth, nil)
		if status != http.StatusOK {
			t.Fatalf("%s: list = %d %s, want 200", tc.name, status, raw)
		}

		listed := decodeClaimList(t, raw).Claims

		got := make([]string, 0, len(listed))
		for _, claim := range listed {
			got = append(got, claim.Principal)
		}

		slices.Sort(got)

		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: principals = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestClaimTokenBoundToJobAndClaim proves that the job token of the apply
// phase is bound to its job and its apply claim: a request with the token
// of another job, or with the token of an ended claim, is refused.
func TestClaimTokenBoundToJobAndClaim(t *testing.T) {
	t.Parallel()

	t.Run("token of another job", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})

		status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-2"),
			registerBody(w, "job-1", "aws_instance.a"))

		if status != http.StatusForbidden {
			t.Fatalf("register with the token of another job = %d %s, want 403", status, raw)
		}

		if refused := decodeClaimError(t, raw); refused.Code != "forbidden" {
			t.Errorf("code = %q, want forbidden", refused.Code)
		}
	})

	t.Run("token of an ended claim", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})

		secret, secretErr := jobtoken.NewSecret()
		if secretErr != nil {
			t.Fatalf("new secret: %v", secretErr)
		}

		ended := liveTokenMatch(time.UnixMilli(1_700_000_000_000).UTC(), secret, "job-3", w.unit)
		ended.Claim.OperationState = durable.StateFailed
		w.tokens.matches[jobtoken.DigestOf(secret)] = ended

		status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), "Bearer "+secret.Reveal(),
			registerBody(w, "job-3", "aws_instance.a"))

		if status != http.StatusUnauthorized {
			t.Fatalf("register with the token of an ended claim = %d %s, want 401", status, raw)
		}

		if refused := decodeClaimError(t, raw); refused.Code != "token-expired" {
			t.Errorf("code = %q, want token-expired", refused.Code)
		}
	})
}

// TestClaimTokenOfTakenOverClaim proves that the claims routes refuse the job
// token of a claim that another runner took over.
// The record keeps the step deadline, not the lease end. After a takeover
// the new claim holds a live lease and the step deadline is still ahead,
// so only the check of the claim token ends the old token. The fake store
// returns the match of the takeover, as a store that lost its own claim
// token match would.
func TestClaimTokenOfTakenOverClaim(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})

	secret, secretErr := jobtoken.NewSecret()
	if secretErr != nil {
		t.Fatalf("new secret: %v", secretErr)
	}

	now := time.UnixMilli(1_700_000_000_000).UTC()
	takenOver := liveTokenMatch(now, secret, "job-4", w.unit)
	takenOver.Token.ExpiresAt = now.Add(130 * time.Second)
	takenOver.Claim.OperationClaimToken = takenOver.Token.ClaimToken + 1
	takenOver.Claim.LeaseEndsAt = now.Add(10 * time.Minute)
	w.tokens.matches[jobtoken.DigestOf(secret)] = takenOver

	for _, call := range []struct {
		method string
		body   any
	}{
		{http.MethodGet, nil},
		{http.MethodPost, registerBody(w, "job-4", "aws_instance.a")},
	} {
		status, raw := w.call(t, call.method, claimPath(w.wsID), "Bearer "+secret.Reveal(), call.body)
		if status != http.StatusUnauthorized {
			t.Fatalf("%s with the token of a claim taken over = %d %s, want 401", call.method, status, raw)
		}

		if refused := decodeClaimError(t, raw); refused.Code != "token-expired" {
			t.Errorf("%s: code = %q, want token-expired", call.method, refused.Code)
		}
	}
}

// TestClaimRegisterConflictRefusals proves the refusal of each conflicting
// register call: overlap answers 409 with the blocking claim ID, and
// replace answers 409 with the closure-unproven code.
func TestClaimRegisterConflictRefusals(t *testing.T) {
	t.Parallel()

	t.Run("overlap", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})
		first := w.registerClaim(t, "job-1", "aws_instance.a")

		status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-2"),
			registerBody(w, "job-2", "aws_instance.a", "aws_instance.b"))

		if status != http.StatusConflict {
			t.Fatalf("register overlap = %d %s, want 409", status, raw)
		}

		refused := decodeClaimError(t, raw)

		if refused.Code != "claim-overlap" {
			t.Errorf("code = %q, want claim-overlap", refused.Code)
		}

		if !strings.Contains(refused.Message, first.ID) {
			t.Errorf("message %q names no blocking claim %s", refused.Message, first.ID)
		}
	})

	t.Run("replace", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})

		status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
			map[string]any{
				"base":      w.base,
				"addresses": []string{"aws_instance.a"},
				"replace":   true,
				"jobID":     "job-1",
			})

		if status != http.StatusConflict {
			t.Fatalf("register replace = %d %s, want 409", status, raw)
		}

		if refused := decodeClaimError(t, raw); refused.Code != "claim.closure-unproven" {
			t.Errorf("code = %q, want claim.closure-unproven", refused.Code)
		}
	})
}

// TestClaimRegisterRequestRefusals proves the refusal of each invalid
// register call: an empty set and an unknown base answer 422.
func TestClaimRegisterRequestRefusals(t *testing.T) {
	t.Parallel()

	t.Run("empty set", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})

		status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
			registerBody(w, "job-1"))

		if status != http.StatusUnprocessableEntity {
			t.Fatalf("register empty set = %d %s, want 422", status, raw)
		}
	})

	t.Run("unknown base", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})

		status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
			map[string]any{"base": "sv-unknown", "addresses": []string{"aws_instance.a"}, "jobID": "job-1"})

		if status != http.StatusUnprocessableEntity {
			t.Fatalf("register unknown base = %d %s, want 422", status, raw)
		}

		if refused := decodeClaimError(t, raw); refused.Code != "claim-bad-base" {
			t.Errorf("code = %q, want claim-bad-base", refused.Code)
		}
	})
}

// TestClaimRegisterOversizeRefused proves the refusal of a register call
// whose address set is too large for one call: more than 10,000 addresses
// or an address longer than 1,024 bytes answers 422 with the unprocessable
// code and names the bound.
func TestClaimRegisterOversizeRefused(t *testing.T) {
	t.Parallel()

	t.Run("too many addresses", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})

		addresses := make([]string, 0, 10_001)
		for i := range 10_001 {
			addresses = append(addresses, fmt.Sprintf("aws_instance.node_%d", i))
		}

		status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
			map[string]any{"base": w.base, "addresses": addresses, "jobID": "job-1"})

		if status != http.StatusUnprocessableEntity {
			t.Fatalf("register too many addresses = %d %s, want 422", status, raw)
		}

		refused := decodeClaimError(t, raw)
		if refused.Code != "unprocessable" {
			t.Errorf("code = %q, want unprocessable", refused.Code)
		}

		// The handler guard words the refusal, so the registry guard alone
		// would give another message.
		if !strings.Contains(refused.Message, "the claim holds 10001 addresses, at most 10000") {
			t.Errorf("message = %q, want the handler refusal that names the bound", refused.Message)
		}
	})

	t.Run("address too long", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})

		status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
			map[string]any{
				"base":      w.base,
				"addresses": []string{strings.Repeat("a", 1_025)},
				"jobID":     "job-1",
			})

		if status != http.StatusUnprocessableEntity {
			t.Fatalf("register address too long = %d %s, want 422", status, raw)
		}

		refused := decodeClaimError(t, raw)
		if refused.Code != "unprocessable" {
			t.Errorf("code = %q, want unprocessable", refused.Code)
		}

		if !strings.Contains(refused.Message, "an address holds more than 1024 bytes") {
			t.Errorf("message = %q, want the handler refusal that names the bound", refused.Message)
		}
	})
}

// TestClaimRegisterWorkspaceRefusals proves the refusal of a register call
// on a bad workspace: missing answers 404, deleted answers 410 and locked
// answers 422 with the claim-locked code. The server ignores an unknown field,
// and a missing credential answers 401.
func TestClaimRegisterWorkspaceRefusals(t *testing.T) {
	t.Parallel()

	t.Run("missing workspace", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})

		status, raw := w.call(t, http.MethodPost, claimPath("ws-missing"), w.bearer("job-1"),
			map[string]any{"base": w.base, "addresses": []string{"aws_instance.a"}, "jobID": "job-1"})

		if status != http.StatusNotFound {
			t.Fatalf("register missing workspace = %d %s, want 404", status, raw)
		}
	})

	t.Run("deleted workspace", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})
		w.deleted.deleted[workspace.ID(w.wsID)] = true
		delete(w.spaces.spaces, workspace.ID(w.wsID))

		status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
			registerBody(w, "job-1", "aws_instance.a"))

		if status != http.StatusGone {
			t.Fatalf("register deleted workspace = %d %s, want 410", status, raw)
		}
	})

	t.Run("locked workspace", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})
		locked := w.spaces.spaces[workspace.ID(w.wsID)]
		locked.Lock = workspace.Lock{
			TokenID:  "",
			JobID:    "",
			LockedAt: time.UnixMilli(1_700_000_000_000).UTC(),
			ID:       "lock-1",
			Holder:   "bob",
			Reason:   "apply",
		}
		w.spaces.spaces[workspace.ID(w.wsID)] = locked

		status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
			registerBody(w, "job-1", "aws_instance.a"))

		if status != http.StatusUnprocessableEntity {
			t.Fatalf("register locked workspace = %d %s, want 422", status, raw)
		}

		if refused := decodeClaimError(t, raw); refused.Code != "claim-locked" {
			t.Errorf("code = %q, want claim-locked", refused.Code)
		}
	})

	t.Run("unknown field", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})

		status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
			map[string]any{
				"base":      w.base,
				"addresses": []string{"aws_instance.a"},
				"jobID":     "job-1",
				"plan":      "oops",
			})

		if status != http.StatusCreated {
			t.Fatalf("register unknown field = %d %s, want 201", status, raw)
		}
	})

	t.Run("no credential", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})

		status, _ := w.call(t, http.MethodPost, claimPath(w.wsID), "",
			registerBody(w, "job-1", "aws_instance.a"))

		if status != http.StatusUnauthorized {
			t.Fatalf("register without credential = %d, want 401", status)
		}
	})
}

var errJobsDown = errors.New("the job store does not answer")

// worldApplyJobs is the reader of jobs of the registry of a claimWorld. It lets each
// job register a claim, so that a test of the handler shows the check of the handler
// alone. With refuse set it refuses each job.
type worldApplyJobs struct{ refuse atomic.Bool }

func (a *worldApplyJobs) CheckApplyJob(context.Context, string, workspace.ID) error {
	if a.refuse.Load() {
		return workspace.ErrClaimNoApply
	}

	return nil
}

// TestClaimRefusalOfTheRegistryIsAudited makes only the registry refuse the job. The
// answer is 403, and the refusal writes the same denied entry.
func TestClaimRefusalOfTheRegistryIsAudited(t *testing.T) {
	t.Parallel()

	log := newTestAudit()
	w := newClaimWorldAudited(t, allowAllAuthorizer{}, log)
	w.applies.refuse.Store(true)

	status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-2"),
		registerBody(w, "job-2", "aws_instance.a"))
	if status != http.StatusForbidden || !strings.Contains(string(raw), "the job has no apply phase") {
		t.Fatalf("register = %d %s, want 403 that says why", status, raw)
	}

	checkClaimDenial(t, w, log, "the job has no apply phase")
}

// planOnlyJobs answers each job as a job that only plans.
type planOnlyJobs struct{ runnerapi.JobReader }

func (p planOnlyJobs) Get(ctx context.Context, id job.ID) (job.Job, error) {
	j, err := p.JobReader.Get(ctx, id)
	if err == nil {
		j.Phases = j.Phases[:1]
	}

	return j, err
}

// brokenJobs reads no job.
type brokenJobs struct{ err error }

func (b brokenJobs) Get(context.Context, job.ID) (job.Job, error) {
	var none job.Job

	return none, b.err
}

// TestClaimNeedsAnApplyPhase registers a claim with a job token whose job cannot
// apply. The registry of the world lets each job pass, so the refusal comes from the
// handler. The server stores no claim, and it writes a denied entry for a denial.
func TestClaimNeedsAnApplyPhase(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		jobs   func(runnerapi.JobReader) runnerapi.JobReader
		status int
		reason string
	}{
		{
			"a plan job", func(r runnerapi.JobReader) runnerapi.JobReader { return planOnlyJobs{JobReader: r} },
			http.StatusForbidden, "the job has no apply phase",
		},
		{
			"a missing job", func(runnerapi.JobReader) runnerapi.JobReader { return brokenJobs{err: job.ErrNotFound} },
			http.StatusConflict, "claim refused: reason job-gone",
		},
		{
			"a job that the store cannot read",
			func(runnerapi.JobReader) runnerapi.JobReader { return brokenJobs{err: errJobsDown} },
			http.StatusInternalServerError, "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			log := newTestAudit()
			w := newClaimWorldWith(t, allowAllAuthorizer{},
				func(b runnerapi.JobBlocker) runnerapi.JobBlocker { return b },
				func(cfg *runnerapi.Config) { cfg.Audit, cfg.Jobs = log, tc.jobs(cfg.Jobs) })

			status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-2"),
				registerBody(w, "job-2", "aws_instance.a"))
			if status != tc.status {
				t.Fatalf("register = %d %s, want %d", status, raw, tc.status)
			}

			claims, err := w.registry.List(t.Context(), workspace.ID(w.wsID))
			if err != nil || len(claims) != 0 {
				t.Errorf("claims = %+v, %v, want none", claims, err)
			}

			checkClaimDenial(t, w, log, tc.reason)
		})
	}
}

// checkClaimDenial checks the one denied entry of a claim on the workspace of w, or
// that there is none for an empty reason.
func checkClaimDenial(t *testing.T, w *claimWorld, log *testAudit, reason string) {
	t.Helper()

	entries := deniedEntries(t, log, string(identity.ActionUnitClaimRegister))

	if reason == "" {
		if len(entries) != 0 {
			t.Errorf("denied entries = %+v, want none", entries)
		}

		return
	}

	if len(entries) != 1 || !strings.HasPrefix(entries[0].Reason, reason) ||
		entries[0].Object != w.unit.String() || entries[0].JobID != "job-2" {
		t.Errorf("denied entries = %+v, want one of job-2 on the workspace with %q", entries, reason)
	}
}
