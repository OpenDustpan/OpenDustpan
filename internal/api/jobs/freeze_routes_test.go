package jobs_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc/apidesctest"
	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/pagetoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// freezeTestNow returns the fixed clock of the freeze route tests. It is in
// the past, so a freeze that starts before it is active for the real clock of
// a service.
func freezeTestNow() time.Time {
	return time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
}

const (
	freezesURL   = "/api/dustpan/v1/namespaces/acme/freezes"
	freezeEndURL = freezesURL + "/current/end"
	// breakBodyFormat is a start body with a breakFreezeReason. The verb
	// fills the reason.
	breakBodyFormat = `{"unit":{"tool":"opentofu","name":"net"},"operation":"plan","pool":"ci",` +
		`"location":{"repository":"acme/infra","ref":"main","directory":"net"},"reason":"check",` +
		`"breakFreezeReason":"%s"}`
)

// fakeFreezes is an in-memory job.FreezeStore. Like the store, it refuses a
// second open freeze of a namespace and keeps the audit entry of each write.
type fakeFreezes struct {
	mu      sync.Mutex
	freezes []job.Freeze
	entries []audit.Entry
	// hideEnded makes ListFreezes omit the ended freezes, as a store does when it
	// loses a write. Only a test sets it.
	hideEnded bool
	// beforeEnd, when set, ends the freeze of the ID before the end of the
	// caller, as another caller of the end does. Only a test sets it.
	beforeEnd func(ctx context.Context, id string) error
	// listCalls counts the calls of ListFreezes. A call above maxListCalls
	// fails, so that a loop that never ends in the handler fails the test
	// and does not hang it. Only a test sets maxListCalls; 0 means no limit.
	listCalls    int
	maxListCalls int
	// listErr, when set, is the error of each ListFreezes call. Only a test
	// sets it.
	listErr error
	// listErrAfter, when above 0, makes listErr fail the calls after it only,
	// so a test fails one read of the handler and not the reads before it.
	// Only a test sets it.
	listErrAfter int
}

var errEndlessList = errors.New("ListFreezes called too often: the loop of the handler does not end")

var _ job.FreezeStore = (*fakeFreezes)(nil)

func (f *fakeFreezes) CreateFreeze(_ context.Context, fr job.Freeze, _ namespace.Fence, e audit.Entry) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if err := fr.Validate(); err != nil {
		return err
	}

	if f.openIn(fr.Namespace) {
		return fmt.Errorf("%w: a freeze of %s is open", job.ErrFreezeActive, fr.Namespace)
	}

	f.freezes = append(f.freezes, fr)
	f.entries = append(f.entries, e)

	return nil
}

func (f *fakeFreezes) EndFreeze(ctx context.Context, id, by string, _ namespace.Fence, e audit.Entry) error {
	if f.beforeEnd != nil {
		if err := f.beforeEnd(ctx, id); err != nil {
			return err
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	for i := range f.freezes {
		fr := &f.freezes[i]
		if fr.ID != id {
			continue
		}

		if !fr.EndsAt.IsZero() {
			return job.ErrFinished
		}

		fr.EndsAt = freezeTestNow()
		fr.EndedBy = by
		f.entries = append(f.entries, e)

		return nil
	}

	return job.ErrNotFound
}

func (f *fakeFreezes) ListFreezes(
	_ context.Context, ns namespace.Name, since time.Time, page job.FreezePage,
) ([]job.Freeze, error) {
	if err := page.Validate(); err != nil {
		return nil, err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.listCalls++
	if err := f.listError(f.listCalls); err != nil {
		return nil, err
	}

	var out []job.Freeze

	for i := range f.freezes {
		fr := &f.freezes[i]
		if f.hideEnded && !fr.EndsAt.IsZero() {
			continue
		}

		if fr.Namespace == ns && (fr.EndsAt.IsZero() || fr.EndsAt.After(since)) {
			out = append(out, *fr)
		}
	}

	slices.SortFunc(out, func(a, b job.Freeze) int {
		return cmp.Or(cmp.Compare(a.StartsAt.UnixMilli(), b.StartsAt.UnixMilli()), cmp.Compare(a.ID, b.ID))
	})

	if page.After.ID != "" {
		after := page.After
		out = slices.DeleteFunc(out, func(fr job.Freeze) bool {
			return cmp.Or(cmp.Compare(fr.StartsAt.UnixMilli(), after.StartsAt.UnixMilli()),
				cmp.Compare(fr.ID, after.ID)) <= 0
		})
	}

	return out[:min(len(out), page.Limit)], nil
}

// listError returns the error of the call number n, or nil. maxListCalls
// stops a loop that never ends, so that the test fails instead of hanging.
// listErrAfter, when above 0, makes listErr fail the calls after it only.
func (f *fakeFreezes) listError(n int) error {
	if f.maxListCalls > 0 && n > f.maxListCalls {
		return errEndlessList
	}

	if f.listErr != nil && (f.listErrAfter == 0 || n > f.listErrAfter) {
		return f.listErr
	}

	return nil
}

// openIn reports whether a freeze of ns has no end. The caller holds mu.
func (f *fakeFreezes) openIn(ns namespace.Name) bool {
	for i := range f.freezes {
		fr := &f.freezes[i]
		if fr.Namespace == ns && fr.EndsAt.IsZero() {
			return true
		}
	}

	return false
}

// activeIn reports whether a freeze of ns is active now.
func (f *fakeFreezes) activeIn(ns namespace.Name) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	now := freezeTestNow()

	for i := range f.freezes {
		fr := &f.freezes[i]
		if fr.Namespace == ns && fr.ActiveAt(now) {
			return true
		}
	}

	return false
}

// freezeStarter is the job service of these tests. Like the service, it
// refuses a start of a changing phase during an active freeze with
// job.ErrFrozen, unless the request is a break-glass start and the caller holds
// the break-freeze action. A plan changes no resource, so a plan start passes.
// It counts only the starts that it lets through.
type freezeStarter struct {
	*fakeStarter

	freezes *fakeFreezes
	authz   identity.Authorizer
}

func (s freezeStarter) StartOnce(ctx context.Context, a job.Actor, req job.StartRequest) (job.Job, bool, error) {
	var refused job.Job

	ns := req.Unit.Namespace()

	if !s.freezes.activeIn(ns) {
		return s.fakeStarter.StartOnce(ctx, a, req)
	}

	if req.BreakGlass == nil {
		if req.Operation == job.OperationPlan {
			return s.fakeStarter.StartOnce(ctx, a, req)
		}

		return refused, false, fmt.Errorf("%w: a change freeze is active", job.ErrFrozen)
	}

	err := s.authz.Authorize(ctx, a.Principal, identity.ActionNamespaceBreakFreeze, identity.NamespaceObject(ns))
	if err != nil {
		return refused, false, fmt.Errorf("%w: a break-glass needs the break-freeze action", job.ErrFrozen)
	}

	return s.fakeStarter.StartOnce(ctx, a, req)
}

// freezeFixture is a handler with the freeze routes and the fakes behind it.
type freezeFixture struct {
	h       testHandler
	freezes *fakeFreezes
	starter *fakeStarter
	audit   *testAudit
	authz   *recordingAuthorizer
}

// namespaceGrantPrefix marks a hold that stands for a grant on the namespace
// and not on the installation. The server gives the break-freeze action only
// through a grant on the installation, so the fixture drops a namespace grant
// of that action, as the real authorizer does. A plain hold of the action
// stands for a grant on the installation, which reaches each namespace.
// TestBreakFreezeIsDeniedOnANamespaceRole in pkg/access proves this rule on
// the real authorizer.
const namespaceGrantPrefix = "ns:"

func newFreezeFixture(t *testing.T, holds ...string) freezeFixture {
	t.Helper()

	kept := make([]string, 0, len(holds))

	for _, hold := range holds {
		if rest, ok := strings.CutPrefix(hold, namespaceGrantPrefix); ok {
			if strings.HasPrefix(rest, string(identity.ActionNamespaceBreakFreeze)+" ") {
				continue
			}

			hold = rest
		}

		kept = append(kept, hold)
	}

	authz := newAuthorizer(kept...)
	freezes := &fakeFreezes{
		mu: sync.Mutex{}, freezes: nil, entries: nil, hideEnded: false, beforeEnd: nil, listCalls: 0, maxListCalls: 0,
		listErr: nil, listErrAfter: 0,
	}
	starter := newFakeStarter(t)
	entries := newTestAudit()

	namespaces, err := namespace.NewService(
		namespace.Config{Store: fakeNamespaces{}, Now: nil, Installation: "test-region"},
	)
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	handler, err := jobsapi.NewHandler(jobsapi.Config{
		Idempotency: nil,
		Edits:       nil,
		Decisions:   nil,
		AddressGate: nil,
		Principals:  nil,
		Namespaces:  namespaces,
		Jobs:        newFakeJobs(),
		Units:       nil,
		Artifacts:   nil, PlanReaders: nil, PlanRevealers: nil,
		Logs:              nil,
		Cursors:           nil,
		Approvers:         gate.ApproverPolicy{Production: false, IsDev: nil},
		Starter:           freezeStarter{fakeStarter: starter, freezes: freezes, authz: authz},
		Freezes:           freezes,
		Workers:           nil,
		Pools:             nil,
		Runners:           nil,
		Authenticator:     tokenAuthenticator{},
		Authorizer:        authz,
		Audit:             entries,
		OnAuditFailure:    nil,
		DenialLimiter:     nil,
		Sessions:          nil,
		Logger:            slog.New(slog.DiscardHandler),
		Now:               freezeTestNow,
		FreshPolicy:       nil,
		Unstored:          nil,
		UnstoredInstaller: nil,
		LastDurable:       nil,
		StateGuard:        nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return freezeFixture{
		h:       testHandler{Handler: handler, served: apidesctest.CheckStatus(t, handler)},
		freezes: freezes,
		starter: starter,
		audit:   entries,
		authz:   authz,
	}
}

// openFreeze stores an open freeze of acme that started an hour ago.
func (f freezeFixture) openFreeze(t *testing.T) {
	t.Helper()

	ns := namespace.Name("acme")

	var entry audit.Entry

	err := f.freezes.CreateFreeze(
		t.Context(),
		job.Freeze{
			ID: ident.NewID("frz-"), Namespace: ns, Reason: "release week",
			StartsAt: freezeTestNow().Add(-time.Hour), EndsAt: time.Time{}, CreatedBy: "al", EndedBy: "",
		},
		namespace.Fence{Namespace: ns, FailoverVersion: 0},
		entry,
	)
	if err != nil {
		t.Fatalf("open freeze: %v", err)
	}
}

// freezeReq returns a request with the token of ada.
func freezeReq(t *testing.T, method, url, body string) *http.Request {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	req.Header.Set("Authorization", "token "+testToken)

	return req
}

// serve sends req to h and returns the answer.
func serveFreeze(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

// freezeRequest sends one request with the token of ada.
func freezeRequest(t *testing.T, h http.Handler, method, url, body string) *httptest.ResponseRecorder {
	t.Helper()

	return serveFreeze(h, freezeReq(t, method, url, body))
}

// freezeWire is the document of a freeze in the answer.
type freezeWire struct {
	ID        string `json:"id"`
	Namespace string `json:"namespace"`
	Reason    string `json:"reason"`
	CreatedBy string `json:"createdBy"`
	EndedBy   string `json:"endedBy"`
	Active    bool   `json:"active"`
}

// listWire is the document of the freeze list in the answer.
type listWire struct {
	Freezes       []freezeWire `json:"freezes"`
	NextPageToken string       `json:"nextPageToken"`
}

func decodeFreeze(t *testing.T, body string) freezeWire {
	t.Helper()

	var out freezeWire
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("freeze body %s: %v", body, err)
	}

	return out
}

func decodeList(t *testing.T, body string) []freezeWire {
	t.Helper()

	page := decodeListPage(t, body)

	return page.Freezes
}

func decodeListPage(t *testing.T, body string) listWire {
	t.Helper()

	var out listWire
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("list body %s: %v", body, err)
	}

	return out
}

// checkCreated creates the freeze of ada and checks the answer and the audit
// entry of the create.
func checkCreated(t *testing.T, f freezeFixture) {
	t.Helper()

	rec := freezeRequest(t, f.h, http.MethodPost, freezesURL, `{"reason":"release week"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", rec.Code, rec.Body.String())
	}

	created := decodeFreeze(t, rec.Body.String())
	if created.CreatedBy != "ada" || created.Reason != "release week" || !created.Active {
		t.Fatalf("created freeze = %+v, want ada's active freeze with the reason", created)
	}

	if len(f.audit.entries) != 0 || len(f.freezes.entries) != 1 {
		t.Fatalf("freeze entries = %d, audit entries = %d, want 1 and 0", len(f.freezes.entries), len(f.audit.entries))
	}

	e := f.freezes.entries[0]
	if e.Subject != "ada" || e.Reason != "release week" {
		t.Fatalf("audit entry = subject %q reason %q, want ada and the reason", e.Subject, e.Reason)
	}
}

// checkListAndEnd lists the active freeze, ends it, and checks that the next
// start is no longer refused.
func checkListAndEnd(t *testing.T, f freezeFixture) {
	t.Helper()

	rec := freezeRequest(t, f.h, http.MethodGet, freezesURL, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s, want 200", rec.Code, rec.Body.String())
	}

	listed := decodeList(t, rec.Body.String())
	if len(listed) != 1 || listed[0].Reason != "release week" || listed[0].CreatedBy != "ada" || !listed[0].Active {
		t.Fatalf("list = %+v, want the one active freeze of ada", listed)
	}

	rec = freezeRequest(t, f.h, http.MethodPost, freezeEndURL, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("end = %d %s, want 200", rec.Code, rec.Body.String())
	}

	if ended := decodeFreeze(t, rec.Body.String()); ended.Active || ended.EndedBy != "ada" {
		t.Fatalf("ended freeze = %+v, want inactive and ended by ada", ended)
	}

	if len(f.freezes.entries) != 2 || f.freezes.entries[1].ObjectID == "" {
		t.Fatalf("freeze entries after the end = %+v, want a create and an end", f.freezes.entries)
	}

	rec = post(t, f.h, testToken, goodBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("start after the end = %d %s, want 201", rec.Code, rec.Body.String())
	}
}

// TestFreezeCreateThenPlanStartAccepted runs the freeze path in order: create,
// a plan start during the freeze, break-glass start, second create, list, end,
// and start again. A plan changes no resource, so the route accepts its start
// during a freeze. The refusal of a start of a
// changing phase is proven by the job service tests and the store conformance
// suite, not here.
func TestFreezeCreateThenPlanStartAccepted(t *testing.T) {
	t.Parallel()

	// The plain break-freeze hold is the grant on the installation.
	f := newFreezeFixture(t,
		planHold,
		string(identity.ActionNamespaceRead)+" acme",
		string(identity.ActionNamespaceManageFreezes)+" acme",
		string(identity.ActionNamespaceBreakFreeze)+" acme",
	)

	checkCreated(t, f)

	rec := post(t, f.h, testToken, goodBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("plan start during the freeze = %d %s, want 201", rec.Code, rec.Body.String())
	}

	if f.starter.calls() != 1 {
		t.Fatalf("starts during the freeze = %d, want 1", f.starter.calls())
	}

	rec = post(t, f.h, testToken, fmt.Sprintf(breakBodyFormat, "hotfix"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("break-glass start = %d %s, want 201", rec.Code, rec.Body.String())
	}

	if f.starter.calls() != 2 || f.starter.requests[1].BreakGlass == nil ||
		f.starter.requests[1].BreakGlass.Reason != "hotfix" {
		t.Fatalf("break-glass request = %+v, want a second start with the reason hotfix", f.starter.requests)
	}

	rec = freezeRequest(t, f.h, http.MethodPost, freezesURL, `{"reason":"second"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("second create = %d %s, want 409", rec.Code, rec.Body.String())
	}

	checkListAndEnd(t, f)
}

// freezeCase is one request of TestFreezeRoutes, sent to a fresh handler.
type freezeCase struct {
	name       string
	holds      []string
	open       bool
	method     string
	url        string
	body       string
	key        bool
	wantStatus int
	wantCode   string
	wantText   string
}

// TestFreezeRoutes checks each answer of the freeze routes and the start
// refusals during a freeze, with one request for each case.
func TestFreezeRoutes(t *testing.T) {
	t.Parallel()

	read := string(identity.ActionNamespaceRead) + " acme"
	manage := string(identity.ActionNamespaceManageFreezes) + " acme"
	breakFreeze := string(identity.ActionNamespaceBreakFreeze) + " acme"
	nsBreakFreeze := namespaceGrantPrefix + breakFreeze
	longReason := strings.Repeat("r", 501)

	tests := []freezeCase{
		{
			name: "create answers 201", holds: []string{read, manage}, open: false,
			method: http.MethodPost, url: freezesURL, body: `{"reason":"release week"}`, key: false,
			wantStatus: http.StatusCreated, wantCode: "", wantText: "",
		},
		{
			name: "create without the freeze action is refused", holds: []string{read}, open: false,
			method: http.MethodPost, url: freezesURL, body: `{"reason":"release week"}`, key: false,
			wantStatus: http.StatusForbidden, wantCode: "", wantText: "",
		},
		{
			name: "create with an empty reason is refused", holds: []string{read, manage}, open: false,
			method: http.MethodPost, url: freezesURL, body: `{"reason":""}`, key: false,
			wantStatus: http.StatusBadRequest, wantCode: "job.invalid", wantText: "1 to 500 characters",
		},
		{
			name: "create with a reason of 501 characters is refused", holds: []string{read, manage}, open: false,
			method: http.MethodPost, url: freezesURL, body: `{"reason":"` + longReason + `"}`, key: false,
			wantStatus: http.StatusBadRequest, wantCode: "job.invalid", wantText: "1 to 500 characters",
		},
		{
			name: "create with an idempotency key is refused", holds: []string{read, manage}, open: false,
			method: http.MethodPost, url: freezesURL, body: `{"reason":"release week"}`, key: true,
			wantStatus: http.StatusBadRequest, wantCode: "", wantText: "",
		},
		{
			name: "second create is refused", holds: []string{read, manage}, open: true,
			method: http.MethodPost, url: freezesURL, body: `{"reason":"second"}`, key: false,
			wantStatus: http.StatusConflict, wantCode: "job.frozen", wantText: "list the freezes",
		},
		{
			name: "end with none active is refused", holds: []string{read, manage}, open: false,
			method: http.MethodPost, url: freezeEndURL, body: "", key: false,
			wantStatus: http.StatusNotFound, wantCode: "job.not-found", wantText: "no change freeze",
		},
		{
			name: "end without the freeze action is refused", holds: []string{read}, open: true,
			method: http.MethodPost, url: freezeEndURL, body: "", key: false,
			wantStatus: http.StatusForbidden, wantCode: "", wantText: "",
		},
		{
			name: "end ends the active freeze", holds: []string{read, manage}, open: true,
			method: http.MethodPost, url: freezeEndURL, body: "", key: false,
			wantStatus: http.StatusOK, wantCode: "", wantText: "",
		},
		{
			name: "list shows the active freeze", holds: []string{read}, open: true,
			method: http.MethodGet, url: freezesURL, body: "", key: false,
			wantStatus: http.StatusOK, wantCode: "", wantText: "release week",
		},
		{
			// A namespace the caller may not read answers the same 404 as an unknown one.
			name: "list without read is refused", holds: nil, open: false,
			method: http.MethodGet, url: freezesURL, body: "", key: false,
			wantStatus: http.StatusNotFound, wantCode: "job.not-found", wantText: "",
		},
		{
			name: "plan start during a freeze is accepted", holds: []string{read, planHold}, open: true,
			method: http.MethodPost, url: jobsURL, body: goodBody, key: false,
			wantStatus: http.StatusCreated, wantCode: "", wantText: "",
		},
		{
			name:       "break-glass start with the action is accepted",
			holds:      []string{read, planHold, breakFreeze},
			open:       true,
			method:     http.MethodPost,
			url:        jobsURL,
			body:       fmt.Sprintf(breakBodyFormat, "hotfix"),
			key:        false,
			wantStatus: http.StatusCreated,
			wantCode:   "",
			wantText:   "",
		},
		{
			name: "break-glass start without the action is refused", holds: []string{read, planHold}, open: true,
			method: http.MethodPost, url: jobsURL, body: fmt.Sprintf(breakBodyFormat, "hotfix"), key: false,
			wantStatus: http.StatusConflict, wantCode: "job.frozen", wantText: "",
		},
		{
			name: "break-glass start with an empty reason is refused", holds: []string{read, planHold, breakFreeze},
			open: true, method: http.MethodPost, url: jobsURL, body: fmt.Sprintf(breakBodyFormat, ""), key: false,
			wantStatus: http.StatusBadRequest, wantCode: "job.invalid", wantText: "",
		},
		{
			name:       "break-glass start with a reason of 501 characters is refused",
			holds:      []string{read, planHold, breakFreeze},
			open:       true,
			method:     http.MethodPost,
			url:        jobsURL,
			body:       fmt.Sprintf(breakBodyFormat, longReason),
			key:        false,
			wantStatus: http.StatusBadRequest,
			wantCode:   "job.invalid",
			wantText:   "1 to 500 characters",
		},
		{
			// The server gives break-freeze through the installation only.
			name: "break-glass start with a namespace grant is refused", holds: []string{read, planHold, nsBreakFreeze},
			open: true, method: http.MethodPost, url: jobsURL, body: fmt.Sprintf(breakBodyFormat, "hotfix"), key: false,
			wantStatus: http.StatusConflict, wantCode: "job.frozen", wantText: "",
		},
		{
			name: "break-glass start with manage-freezes only is refused", holds: []string{read, planHold, manage},
			open: true, method: http.MethodPost, url: jobsURL, body: fmt.Sprintf(breakBodyFormat, "hotfix"), key: false,
			wantStatus: http.StatusConflict, wantCode: "job.frozen", wantText: "",
		},
		{
			name: "create with break-freeze only is refused", holds: []string{read, breakFreeze}, open: false,
			method: http.MethodPost, url: freezesURL, body: `{"reason":"release week"}`, key: false,
			wantStatus: http.StatusForbidden, wantCode: "", wantText: "",
		},
		{
			name: "end with break-freeze only is refused", holds: []string{read, breakFreeze}, open: true,
			method: http.MethodPost, url: freezeEndURL, body: "", key: false,
			wantStatus: http.StatusForbidden, wantCode: "", wantText: "",
		},
		{
			name: "list of an unknown namespace is refused", holds: []string{read}, open: false,
			method: http.MethodGet, url: "/api/dustpan/v1/namespaces/unknown/freezes", body: "", key: false,
			wantStatus: http.StatusNotFound, wantCode: "job.not-found", wantText: "",
		},
		{
			name: "list of a namespace with SQL text is refused", holds: []string{read}, open: false,
			method: http.MethodGet, url: "/api/dustpan/v1/namespaces/acme%27%20OR%201%3D1%20--/freezes", body: "",
			key: false, wantStatus: http.StatusNotFound, wantCode: "job.not-found", wantText: "",
		},
		{
			name: "list of a malformed namespace ID is refused", holds: []string{read}, open: false,
			method: http.MethodGet, url: "/api/dustpan/v1/namespaces/%00%2e%2e/freezes", body: "", key: false,
			wantStatus: http.StatusNotFound, wantCode: "job.not-found", wantText: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newFreezeFixture(t, tt.holds...)
			if tt.open {
				f.openFreeze(t)
			}

			req := freezeReq(t, tt.method, tt.url, tt.body)
			if tt.key {
				req.Header.Set("Idempotency-Key", "freeze-key-1")
			}

			rec := serveFreeze(f.h, req)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body.String(), tt.wantStatus)
			}

			if tt.wantCode != "" || tt.wantText != "" {
				checkErrorBody(t, rec.Body.String(), tt.wantCode, tt.wantText)
			}
		})
	}
}

func TestFreezeListPaging(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
		string(identity.ActionNamespaceManageFreezes)+" acme")

	for _, reason := range []string{"first", "second", "third"} {
		rec := freezeRequest(t, f.h, http.MethodPost, freezesURL, `{"reason":"`+reason+`"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %q = %d %s, want 201", reason, rec.Code, rec.Body.String())
		}

		rec = freezeRequest(t, f.h, http.MethodPost, freezeEndURL, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("end %q = %d %s, want 200", reason, rec.Code, rec.Body.String())
		}
	}

	// The freezes start at one time, so the list orders them by ID. The pages
	// together must hold each freeze once.
	var reasons []string

	first := checkFreezePage(t, f, "", &reasons)
	if first.NextPageToken == "" {
		t.Fatal("the first page has no page token")
	}

	second := checkFreezePage(t, f, first.NextPageToken, &reasons)
	if second.NextPageToken == "" {
		t.Fatal("the second page has no page token")
	}

	last := checkFreezePage(t, f, second.NextPageToken, &reasons)
	if last.NextPageToken != "" {
		t.Fatalf("the last page has a page token: %s", last.NextPageToken)
	}

	slices.Sort(reasons)

	if want := []string{"first", "second", "third"}; !slices.Equal(reasons, want) {
		t.Fatalf("the pages hold %v, want each of %v once", reasons, want)
	}

	rec := freezeRequest(t, f.h, http.MethodGet, freezesURL+"?pageSize=1000", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a large limit = %d %s, want 400", rec.Code, rec.Body.String())
	}

	checkErrorBody(t, rec.Body.String(), "request.invalid-query", "")

	checkPageTokenDenial(t, f)
}

// freezeTokenForTest is the wire shape of the page token of the freeze list.
type freezeTokenForTest struct {
	After       string `json:"f"`
	Fingerprint string `json:"n"`
}

func encodeFreezeToken(t *testing.T, after, fingerprintInput string) string {
	t.Helper()

	wire := freezeTokenForTest{After: after, Fingerprint: pagetoken.Fingerprint(fingerprintInput)}

	token, err := pagetoken.Encode(wire)
	if err != nil {
		t.Fatalf("encode page token: %v", err)
	}

	return token
}

// Layer: the page-token guard of the freeze list. Each hostile token answers
// 400 and no freeze. Remove the guard and a token of another namespace or with
// an unknown freeze ID gives a page.
func TestFreezeListRefusesHostilePageTokens(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		raw       string // sent as it is, when set
		after     string
		input     string
		afterIsID bool // after is the ID of the first freeze
	}{
		{name: "malformed token", raw: "not-a-token", after: "", input: "", afterIsID: false},
		{name: "token of another namespace", raw: "", after: "", input: "ns=other", afterIsID: true},
		{name: "token with an unknown freeze ID", raw: "", after: "frz-unknown", input: "ns=acme", afterIsID: false},
		{name: "token with SQL text as the ID", raw: "", after: "frz-1' OR 1=1 --", input: "ns=acme", afterIsID: false},
		{name: "token with no freeze ID", raw: "", after: "", input: "ns=acme", afterIsID: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Each case has its own fixture: the denial limiter keeps one entry for
			// repeated refusals of one principal, so a shared audit log would hide
			// the entry of the later cases.
			f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
				string(identity.ActionNamespaceManageFreezes)+" acme")
			firstID := seedEndedFreezes(t, f)

			token := tt.raw
			if token == "" {
				after := tt.after
				if tt.afterIsID {
					after = firstID
				}

				token = encodeFreezeToken(t, after, tt.input)
			}

			// A page token is base64url, so the URL needs no escape.
			rec := freezeRequest(t, f.h, http.MethodGet, freezesURL+"?pageSize=1&pageToken="+token, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("list = %d %s, want 400", rec.Code, rec.Body.String())
			}

			checkErrorBody(t, rec.Body.String(), "request.page-token-invalid", "")

			if body := rec.Body.String(); strings.Contains(body, "first") || strings.Contains(body, "second") {
				t.Fatalf("the refused list holds a freeze: %s", body)
			}

			checkPageTokenDenial(t, f)
		})
	}
}

// seedEndedFreezes opens and ends two freezes, "first" and "second", and
// returns the ID of the first.
func seedEndedFreezes(t *testing.T, f freezeFixture) string {
	t.Helper()

	for _, reason := range []string{"first", "second"} {
		rec := freezeRequest(t, f.h, http.MethodPost, freezesURL, `{"reason":"`+reason+`"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %q = %d %s, want 201", reason, rec.Code, rec.Body.String())
		}

		if rec = freezeRequest(t, f.h, http.MethodPost, freezeEndURL, ""); rec.Code != http.StatusOK {
			t.Fatalf("end %q = %d %s, want 200", reason, rec.Code, rec.Body.String())
		}
	}

	return decodeList(t, freezeRequest(t, f.h, http.MethodGet, freezesURL, "").Body.String())[0].ID
}

func checkPageTokenDenial(t *testing.T, f freezeFixture) {
	t.Helper()

	entries, err := f.audit.List(t.Context(), namespace.Name("acme"), audit.Page{Size: 0, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	if len(entries.Entries) != 1 {
		t.Fatalf("audit entries = %+v, want one named denial", entries.Entries)
	}

	// The list route checks namespace:read, so the denial names that action.
	if e := entries.Entries[0]; e.Outcome != audit.OutcomeDenied || e.Reason == "" ||
		e.Action != string(identity.ActionNamespaceRead) {
		t.Fatalf("audit entry = %+v, want a named denial of %s", e, identity.ActionNamespaceRead)
	}
}

// TestFreezeListBadPageTokenAudited checks the refusal of a bad page token of
// the freeze list: the answer is 400, its text names the list route as the
// command that helps, and the denial entry names namespace:read. Remove the
// refusal, its text or its entry, and this test fails.
func TestFreezeListBadPageTokenAudited(t *testing.T) {
	t.Parallel()

	// The seeding opens and ends freezes, so the caller holds the manage
	// action too. The refusal itself needs the read action only.
	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
		string(identity.ActionNamespaceManageFreezes)+" acme")
	seedEndedFreezes(t, f)

	rec := freezeRequest(t, f.h, http.MethodGet, freezesURL+"?pageSize=1&pageToken=not-a-token", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("list with a bad page token = %d %s, want 400", rec.Code, rec.Body.String())
	}

	checkErrorBody(t, rec.Body.String(), "request.page-token-invalid",
		"GET /api/dustpan/v1/namespaces/{namespace}/freezes")

	checkPageTokenDenial(t, f)
}

// checkFreezePage reads the page of token with a page size of 1, checks that
// it holds one freeze, and appends the reason of that freeze to reasons.
func checkFreezePage(t *testing.T, f freezeFixture, token string, reasons *[]string) listWire {
	t.Helper()

	url := freezesURL + "?pageSize=1"
	if token != "" {
		url += "&pageToken=" + token
	}

	page := decodeListPage(t, freezeRequest(t, f.h, http.MethodGet, url, "").Body.String())
	if len(page.Freezes) != 1 {
		t.Fatalf("page of %q = %+v, want one freeze", token, page)
	}

	*reasons = append(*reasons, page.Freezes[0].Reason)

	return page
}

func TestFreezeReasonIsEncoded(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
		string(identity.ActionNamespaceManageFreezes)+" acme")

	reason := `<script>alert(1)</script>`
	body, err := json.Marshal(freezeBodyForTest(reason))
	if err != nil {
		t.Fatalf("marshal the reason: %v", err)
	}

	rec := freezeRequest(t, f.h, http.MethodPost, freezesURL, string(body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", rec.Code, rec.Body.String())
	}

	listed := freezeRequest(t, f.h, http.MethodGet, freezesURL, "").Body.String()
	if !strings.Contains(listed, `\u003cscript\u003e`) || strings.Contains(listed, `<script>`) {
		t.Fatalf("the list does not encode the reason: %s", listed)
	}
}

func freezeBodyForTest(reason string) map[string]string {
	return map[string]string{"reason": reason}
}

func TestFreezeRejectsLargeBody(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
		string(identity.ActionNamespaceManageFreezes)+" acme")

	reason := strings.Repeat("x", 1<<20)
	rec := freezeRequest(t, f.h, http.MethodPost, freezesURL, `{"reason":"`+reason+`"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a 1 MB reason = %d %s, want 400", rec.Code, rec.Body.String())
	}

	if len(f.freezes.freezes) != 0 {
		t.Fatalf("freezes after the refused create = %d, want 0", len(f.freezes.freezes))
	}

	checkFreezeDenial(t, f)
}

func TestFreezeUnknownNamespaceIsRefused(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
		string(identity.ActionNamespaceManageFreezes)+" acme")

	rec := freezeRequest(t, f.h, http.MethodPost,
		"/api/dustpan/v1/namespaces/unknown/freezes", `{"reason":"release week"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("create on an unknown namespace = %d %s, want 404", rec.Code, rec.Body.String())
	}

	if len(f.freezes.freezes) != 0 {
		t.Fatalf("freezes after the refused create = %d, want 0", len(f.freezes.freezes))
	}
}

// TestFreezeEndAnswers500WhenTheStoreOmitsTheEndedFreeze checks the guard after
// the end: a store that does not list the freeze it just ended is a failure of
// the store, and the route answers 500 instead of an empty freeze.
func TestFreezeEndAnswers500WhenTheStoreOmitsTheEndedFreeze(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
		string(identity.ActionNamespaceManageFreezes)+" acme")
	f.openFreeze(t)
	f.freezes.hideEnded = true

	rec := freezeRequest(t, f.h, http.MethodPost, freezeEndURL, "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("end with an unlisted freeze = %d %s, want 500", rec.Code, rec.Body.String())
	}

	if len(f.freezes.freezes) != 1 || f.freezes.freezes[0].EndsAt.IsZero() {
		t.Fatalf("store after the end = %+v, want the one freeze, ended", f.freezes.freezes)
	}

	// The refusal of the answer has its entry, with the reason of the store
	// that does not list the freeze it just ended.
	checkDenialOf(t, f, identity.ActionNamespaceManageFreezes, "does not list")
}

// damagedFreeze returns an ended freeze of acme with an empty ID, which starts
// at the given minute before the fixed clock.
func damagedFreeze(minutesBefore int) job.Freeze {
	return job.Freeze{
		ID: "", Namespace: "acme", Reason: "damaged",
		StartsAt:  freezeTestNow().Add(-time.Duration(minutesBefore) * time.Minute),
		EndsAt:    freezeTestNow().Add(-time.Minute),
		CreatedBy: "al", EndedBy: "al",
	}
}

// Layer: the list route. A store that gives out a freeze with an empty ID is
// damaged: no page token can follow it, so the route answers 500 and lists no
// freeze. Remove the empty-ID check of listFreezes and this test fails.
func TestFreezeListRefusesAFreezeWithAnEmptyID(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme")
	f.freezes.freezes = []job.Freeze{damagedFreeze(10)}

	rec := freezeRequest(t, f.h, http.MethodGet, freezesURL, "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("list with a damaged freeze = %d %s, want 500", rec.Code, rec.Body.String())
	}

	if strings.Contains(rec.Body.String(), `"freezes"`) {
		t.Fatalf("list with a damaged freeze = %s, want no freeze in the answer", rec.Body.String())
	}

	checkDenialOf(t, f, identity.ActionNamespaceRead, "damaged")
}

var errListDown = errors.New("the freeze list is down")

// Fail closed: a list whose store read fails answers 500 and writes one denial
// entry. Remove the denial of the read failure of listFreezes and this test
// fails.
func TestFreezeListWhenTheStoreFailsWritesOneDenial(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme")
	f.freezes.listErr = errListDown

	rec := freezeRequest(t, f.h, http.MethodGet, freezesURL, "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("list with a failed store = %d %s, want 500", rec.Code, rec.Body.String())
	}

	checkDenialOf(t, f, identity.ActionNamespaceRead, "could not be read")
}

// Fail closed: an end whose read of the active freeze fails answers 500,
// changes no freeze, and writes one denial entry. Remove the denial of the
// read failure of endFreeze and this test fails.
func TestFreezeEndWhenTheReadFailsWritesOneDenial(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
		string(identity.ActionNamespaceManageFreezes)+" acme")
	f.openFreeze(t)
	f.freezes.listErr = errListDown

	rec := freezeRequest(t, f.h, http.MethodPost, freezeEndURL, "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("end with a failed read = %d %s, want 500", rec.Code, rec.Body.String())
	}

	if strings.Contains(rec.Body.String(), errListDown.Error()) {
		t.Fatalf("answer %s holds the text of the store error", rec.Body.String())
	}

	if len(f.freezes.freezes) != 1 || !f.freezes.freezes[0].EndsAt.IsZero() {
		t.Fatalf("store after the failed read = %+v, want the one freeze, open", f.freezes.freezes)
	}

	checkDenialOf(t, f, identity.ActionNamespaceManageFreezes, "could not be read")
}

// Fail closed: when the read for the answer fails after the end committed,
// the end answers 500, keeps the end, and the refusal of the answer has its
// own denial entry. Only the second ListFreezes call fails, so the test
// reaches the read of freezeByID and not the read of the active freeze, which
// TestFreezeEndWhenTheReadFailsWritesOneDenial fails at first. Remove the
// denial of that read and this test fails.
func TestFreezeEndWhenTheReadAfterTheEndFailsWritesOneDenial(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
		string(identity.ActionNamespaceManageFreezes)+" acme")
	f.openFreeze(t)
	f.freezes.listErr = errListDown
	f.freezes.listErrAfter = 1

	rec := freezeRequest(t, f.h, http.MethodPost, freezeEndURL, "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("end with a failed read after the end = %d %s, want 500", rec.Code, rec.Body.String())
	}

	if len(f.freezes.freezes) != 1 || f.freezes.freezes[0].EndsAt.IsZero() {
		t.Fatalf("store after the failed read = %+v, want the one freeze, ended", f.freezes.freezes)
	}

	checkDenialOf(t, f, identity.ActionNamespaceManageFreezes, "could not be read")
}

// Layer: the end route. The page read after the end is full, and its last
// freeze has an empty ID. An empty cursor reads the first page again, so the
// loop would never end. The route must fail at once with a damaged freeze.
// Restore the old cursor step of freezeByID and this test fails: the fake
// stops the loop and returns errEndlessList after 10 reads.
func TestFreezeEndWithAnEmptyIDInTheMiddleOfAPageEndsTheLoop(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
		string(identity.ActionNamespaceManageFreezes)+" acme")
	f.openFreeze(t)

	// A full first page whose last freeze has no ID, ahead of the open freeze.
	for i := job.MaxFreezePage; i >= 1; i-- {
		fr := damagedFreeze(100 + i)
		if i > 1 {
			fr.ID = fmt.Sprintf("frz-old-%03d", i)
		}

		f.freezes.freezes = append(f.freezes.freezes, fr)
	}

	f.freezes.maxListCalls = 10

	rec := freezeRequest(t, f.h, http.MethodPost, freezeEndURL, "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("end with a damaged freeze on the page = %d %s, want 500", rec.Code, rec.Body.String())
	}

	if f.freezes.listCalls > 3 {
		t.Fatalf("ListFreezes calls = %d, want at most 3: the loop must stop at the damaged freeze",
			f.freezes.listCalls)
	}

	// The refusal of the damaged freeze has its entry, which names freeze
	// management on the namespace.
	checkDenialOf(t, f, identity.ActionNamespaceManageFreezes, "damaged")
}

// TestFreezeEndAfterAnotherCallerEndedTheFreeze checks the end of a freeze that
// another caller ended after the read of the handler: the end answers 404, no
// state change, and one denial entry.
func TestFreezeEndAfterAnotherCallerEndedTheFreeze(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
		string(identity.ActionNamespaceManageFreezes)+" acme")
	f.openFreeze(t)

	f.freezes.beforeEnd = func(_ context.Context, id string) error {
		f.freezes.mu.Lock()
		defer f.freezes.mu.Unlock()

		for i := range f.freezes.freezes {
			fr := &f.freezes.freezes[i]
			if fr.ID == id && fr.EndsAt.IsZero() {
				fr.EndsAt = freezeTestNow()
				fr.EndedBy = "ada"
			}
		}

		return nil
	}

	rec := freezeRequest(t, f.h, http.MethodPost, freezeEndURL, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("end of a freeze that another caller ended = %d %s, want 404", rec.Code, rec.Body.String())
	}

	checkErrorBody(t, rec.Body.String(), "job.not-found", "no change freeze")

	if len(f.freezes.entries) != 1 {
		t.Fatalf("freeze entries after the refused end = %d, want 1", len(f.freezes.entries))
	}

	checkFreezeDenial(t, f)
}

var errEnd = errors.New("the end write is down")

// TestFreezeEndWhenTheStoreFails checks the end of a freeze that the store
// refuses with an error other than an ended freeze: the end answers 500, the
// freeze stays open, and one denial entry records the refusal.
func TestFreezeEndWhenTheStoreFails(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
		string(identity.ActionNamespaceManageFreezes)+" acme")
	f.openFreeze(t)

	f.freezes.beforeEnd = func(context.Context, string) error { return errEnd }

	rec := freezeRequest(t, f.h, http.MethodPost, freezeEndURL, "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("end with a failed store = %d %s, want 500", rec.Code, rec.Body.String())
	}

	if strings.Contains(rec.Body.String(), errEnd.Error()) {
		t.Fatalf("answer %s holds the text of the store error", rec.Body.String())
	}

	if len(f.freezes.freezes) != 1 || !f.freezes.freezes[0].EndsAt.IsZero() {
		t.Fatalf("store after the failed end = %+v, want the one freeze, open", f.freezes.freezes)
	}

	checkFreezeDenial(t, f)
}

func TestFreezeSQLNamespaceMatchesNoRow(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
		string(identity.ActionNamespaceManageFreezes)+" acme")

	url := "/api/dustpan/v1/namespaces/acme%27%20OR%201%3D1%20--/freezes"
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := freezeRequest(t, f.h, method, url, `{"reason":"release week"}`)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s with SQL in the namespace = %d %s, want 404", method, rec.Code, rec.Body.String())
		}
	}

	if len(f.freezes.freezes) != 0 {
		t.Fatalf("freezes after the hostile names = %d, want 0", len(f.freezes.freezes))
	}
}

func TestFreezeConcurrentCreates(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
		string(identity.ActionNamespaceManageFreezes)+" acme")

	answers := make(chan int, 2)
	for range 2 {
		go func() {
			answers <- freezeRequest(t, f.h, http.MethodPost, freezesURL, `{"reason":"release week"}`).Code
		}()
	}

	var created, refused int
	for range 2 {
		switch code := <-answers; code {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			refused++
		default:
			t.Fatalf("concurrent create = %d, want 201 or 409", code)
		}
	}

	if created != 1 || refused != 1 {
		t.Fatalf("concurrent creates = %d created and %d refused, want one of each", created, refused)
	}

	listed := decodeList(t, freezeRequest(t, f.h, http.MethodGet, freezesURL, "").Body.String())
	if len(listed) != 1 || !listed[0].Active {
		t.Fatalf("freezes after the race = %+v, want one active freeze", listed)
	}
}

func TestFreezeRefusalsWriteAuditEntries(t *testing.T) {
	t.Parallel()

	holds := []string{
		string(identity.ActionNamespaceRead) + " acme",
		string(identity.ActionNamespaceManageFreezes) + " acme",
	}

	cases := []struct {
		name, method, url, body string
		want                    int
	}{
		{"end with none active", http.MethodPost, freezeEndURL, "", http.StatusNotFound},
		{"invalid reason", http.MethodPost, freezesURL, `{"reason":""}`, http.StatusBadRequest},
		{"second create", http.MethodPost, freezesURL, `{"reason":"second"}`, http.StatusConflict},
		{"malformed body", http.MethodPost, freezesURL, `{"reason":`, http.StatusBadRequest},
		{"unknown field", http.MethodPost, freezesURL, `{"reason":"x","extra":1}`, http.StatusBadRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFreezeFixture(t, holds...)
			if tc.name == "second create" {
				f.openFreeze(t)
			}

			rec := freezeRequest(t, f.h, tc.method, tc.url, tc.body)
			if rec.Code != tc.want {
				t.Fatalf("%s %s = %d %s, want %d", tc.method, tc.url, rec.Code, rec.Body.String(), tc.want)
			}

			checkFreezeDenial(t, f)
		})
	}
}

// checkDenialOf checks that the audit log of acme holds one denial of action,
// with want in its reason.
func checkDenialOf(t *testing.T, f freezeFixture, action identity.Action, want string) {
	t.Helper()

	page := audit.Page{Size: 0, Before: 0}

	entries, err := f.audit.List(t.Context(), namespace.Name("acme"), page)
	if err != nil {
		t.Fatalf("List audit = %v", err)
	}

	if len(entries.Entries) != 1 {
		t.Fatalf("denial entries = %d, want 1", len(entries.Entries))
	}

	e := entries.Entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Action != string(action) || !strings.Contains(e.Reason, want) {
		t.Fatalf("denial entry = %+v, want a denial of %s with %q in the reason", e, action, want)
	}
}

func checkFreezeDenial(t *testing.T, f freezeFixture) {
	t.Helper()

	page := audit.Page{Size: 0, Before: 0}
	entries, err := f.audit.List(t.Context(), namespace.Name("acme"), page)
	if err != nil {
		t.Fatalf("List audit = %v", err)
	}

	if len(entries.Entries) != 1 {
		t.Fatalf("denial entries = %d, want 1", len(entries.Entries))
	}

	e := entries.Entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Action != string(identity.ActionNamespaceManageFreezes) ||
		e.Reason == "" {
		t.Fatalf("denial entry = %+v, want a named denial of freeze management", e)
	}
}

func TestFreezeKeyRefusalWritesAuditEntry(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, url string }{{"create", freezesURL}, {"end", freezeEndURL}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
				string(identity.ActionNamespaceManageFreezes)+" acme")
			f.openFreeze(t)

			req := freezeReq(t, http.MethodPost, tc.url, `{"reason":"release week"}`)
			req.Header.Set("Idempotency-Key", "freeze-key-1")

			rec := serveFreeze(f.h, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s with a key = %d %s, want 400", tc.name, rec.Code, rec.Body.String())
			}

			checkFreezeDenial(t, f)
		})
	}
}

// A break-glass start whose reason is not valid writes a denial entry, like
// each other refusal of a start.
func TestBreakGlassReasonRefusalWritesAuditEntry(t *testing.T) {
	t.Parallel()

	for name, reason := range map[string]string{"empty": "", "501 characters": strings.Repeat("r", 501)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme",
				string(identity.ActionNamespaceBreakFreeze)+" acme")
			f.openFreeze(t)

			rec := post(t, f.h, testToken, fmt.Sprintf(breakBodyFormat, reason))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("break-glass start with a %s reason = %d %s, want 400", name, rec.Code, rec.Body.String())
			}

			entries, err := f.audit.List(t.Context(), namespace.Name("acme"), audit.Page{Size: 0, Before: 0})
			if err != nil {
				t.Fatalf("List audit = %v", err)
			}

			if len(entries.Entries) != 1 || entries.Entries[0].Outcome != audit.OutcomeDenied ||
				entries.Entries[0].Reason == "" {
				t.Fatalf("audit entries = %+v, want one named denial", entries.Entries)
			}

			if f.starter.calls() != 0 {
				t.Fatalf("starts after the refused reason = %d, want 0", f.starter.calls())
			}
		})
	}
}

func TestBreakGlassRefusalWritesAuditEntry(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, startsPlan()...)
	f.openFreeze(t)

	rec := post(t, f.h, testToken, fmt.Sprintf(breakBodyFormat, "hotfix"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("break-glass start = %d %s, want 409", rec.Code, rec.Body.String())
	}

	page := audit.Page{Size: 0, Before: 0}
	entries, err := f.audit.List(t.Context(), namespace.Name("acme"), page)
	if err != nil {
		t.Fatalf("List audit = %v", err)
	}

	if len(entries.Entries) != 1 || !strings.Contains(entries.Entries[0].Reason, reasonFrozenText) {
		t.Fatalf("audit entries = %+v, want one denial of a frozen start", entries.Entries)
	}
}

const reasonFrozenText = "a change freeze is active"

// TestFrozenRefusalTextNamesListRoute checks the text of the 409 job.frozen
// answer of a refused start: it names the freeze list route as the command
// that helps. The text comes from job.ErrFrozen, so the test fails when that
// text loses the route.
func TestFrozenRefusalTextNamesListRoute(t *testing.T) {
	t.Parallel()

	f := newFreezeFixture(t, startsPlan()...)
	f.openFreeze(t)

	rec := post(t, f.h, testToken, fmt.Sprintf(breakBodyFormat, "hotfix"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("break-glass start without the action = %d %s, want 409", rec.Code, rec.Body.String())
	}

	checkErrorBody(t, rec.Body.String(), "job.frozen", "GET /api/dustpan/v1/namespaces/{namespace}/freezes")
}

func TestStartRequestBreakFreezeReasonIsOptional(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("../apidesc/openapi.json")
	if err != nil {
		t.Fatalf("read the API description: %v", err)
	}

	var document struct {
		Components json.RawMessage `json:"components"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decode the API description: %v", err)
	}

	var components struct {
		Schemas map[string]json.RawMessage `json:"schemas"`
	}
	if err := json.Unmarshal(document.Components, &components); err != nil {
		t.Fatalf("decode the components: %v", err)
	}

	var startRequest struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(components.Schemas["StartJobRequest"], &startRequest); err != nil {
		t.Fatalf("decode StartJobRequest: %v", err)
	}

	for _, field := range startRequest.Required {
		if field == "breakFreezeReason" {
			t.Fatal("breakFreezeReason is required in the API description")
		}
	}
}

// errBrokenAuthorizer is the failure of an authorizer in the point-of-use cases.
var errBrokenAuthorizer = errors.New("authorizer broken")

// reasonDenied and reasonAuthzFailed are the reasons that the denial entries of
// the point-of-use check start with.
const (
	reasonDenied      = "the principal does not hold namespace:manage-freezes"
	reasonAuthzFailed = refusal.ReasonFailed
	reasonOutage      = refusal.ReasonStoreLost
)

// freezeWriteCase is one write that reaches the handler of a freeze write
// after the route wrapper allowed it.
type freezeWriteCase struct {
	name   string
	url    string
	body   string
	open   bool
	fail   error
	reason string
	status int
}

// A route row that loses its action must not open the freeze writes: the
// handler checks namespace:manage-freezes again at the point of use. The
// authorizer lets the check of the route wrapper pass once, as a row with no
// action would, and then follows its holds. Each case fails when the check of
// the handler is removed.
func TestFreezeWritesCheckTheActionAgainInTheHandler(t *testing.T) {
	t.Parallel()

	end := freezesURL + "/current/end"
	cases := []freezeWriteCase{
		{"create is denied", freezesURL, `{"reason":"release week"}`, false, nil, reasonDenied, http.StatusForbidden},
		{"end is denied", end, "", true, nil, reasonDenied, http.StatusForbidden},
		{
			"create with a failed authorizer", freezesURL, `{"reason":"release week"}`, false,
			errBrokenAuthorizer, reasonAuthzFailed, http.StatusForbidden,
		},
		{
			"create with a lost store", freezesURL, `{"reason":"release week"}`, false,
			fmt.Errorf("read the grants: %w", namespace.ErrUnavailable), reasonOutage, http.StatusServiceUnavailable,
		},
		{
			"end with a lost store", end, "", true,
			fmt.Errorf("read the grants: %w", namespace.ErrUnavailable), reasonOutage, http.StatusServiceUnavailable,
		},
		{
			"end with a failed authorizer", end, "", true, errBrokenAuthorizer, reasonAuthzFailed,
			http.StatusForbidden,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			checkFreezeWriteRefused(t, c)
		})
	}
}

// checkFreezeWriteRefused sends the write of c and checks that the store
// holds no change and that the audit log holds one named denial.
func checkFreezeWriteRefused(t *testing.T, c freezeWriteCase) {
	t.Helper()

	manage := string(identity.ActionNamespaceManageFreezes) + " acme"
	f := newFreezeFixture(t, string(identity.ActionNamespaceRead)+" acme")
	f.authz.once[manage] = true

	if c.fail != nil {
		f.authz.fail[manage] = c.fail
	}

	if c.open {
		f.openFreeze(t)
	}

	before, entriesBefore := len(f.freezes.freezes), len(f.freezes.entries)

	rec := freezeRequest(t, f.h, http.MethodPost, c.url, c.body)
	if rec.Code != c.status || (rec.Header().Get("Retry-After") != "") != (c.status == http.StatusServiceUnavailable) {
		t.Fatalf("%s = %d %s, want %d", c.name, rec.Code, rec.Body.String(), c.status)
	}

	if len(f.freezes.freezes) != before || len(f.freezes.entries) != entriesBefore {
		t.Fatalf("freezes = %d (was %d), freeze entries = %d (was %d), want no write",
			len(f.freezes.freezes), before, len(f.freezes.entries), entriesBefore)
	}

	if c.open && !f.freezes.activeIn("acme") {
		t.Fatal("the refused end changed the active freeze")
	}

	checkOneFreezeDenial(t, f.audit, c.reason)
}

// checkOneFreezeDenial checks that the audit log holds one denial of
// namespace:manage-freezes with a reason that starts with reason.
func checkOneFreezeDenial(t *testing.T, log *testAudit, reason string) {
	t.Helper()

	entries, err := log.List(t.Context(), namespace.Name("acme"), audit.Page{Size: 0, Before: 0})
	if err != nil {
		t.Fatalf("List audit = %v", err)
	}

	if len(entries.Entries) != 1 {
		t.Fatalf("audit entries = %+v, want one denial", entries.Entries)
	}

	e := entries.Entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Action != string(identity.ActionNamespaceManageFreezes) ||
		!strings.HasPrefix(e.Reason, reason) {
		t.Fatalf("audit entry = %+v, want a denial of manage-freezes with reason %q", e, reason)
	}
}
