package tfe_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// twoTokenAuthenticator knows two tokens of one subject. Each token is a
// stored access token with its own ID, so each can have its own access limit.
type twoTokenAuthenticator struct{}

func (twoTokenAuthenticator) AuthenticateToken(_ context.Context, raw string) (identity.Principal, error) {
	ids := map[string]string{
		"token-a":       "tok-a",
		"token-b":       "tok-b",
		"token-session": "",
		"token-job":     "",
		"token-job-a":   "",
		"token-no-job":  "",
	}

	id, ok := ids[raw]
	if !ok {
		return identity.Principal{}, identity.ErrUnauthenticated
	}

	jobs := map[string]string{"token-job": "job-b", "token-job-a": "job-a", "token-no-job": ""}

	if jobID, isJob := jobs[raw]; isJob {
		return identity.Principal{
			TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
			Subject: "tester", DisplayName: "Tester", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
			Kind: "", Credential: identity.CredentialJobToken, JobID: jobID,
		}, nil
	}

	return identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject:        "tester",
		DisplayName:    "Tester",
		Admin:          false,
		TokenID:        id,
		TokenExpiresAt: time.Time{},
		Kind:           "",
		Credential:     identity.CredentialAccessToken,
		JobID:          "",
	}, nil
}

func newTwoTokenHandler(t *testing.T, ws tfe.WorkspaceService, guard *fakeGuard) *tfe.Handler {
	t.Helper()

	return newTwoTokenHandlerWithAudit(t, ws, guard, newTestAudit())
}

func newTwoTokenHandlerWithAudit(
	t *testing.T, ws tfe.WorkspaceService, guard *fakeGuard, entries *testAudit,
) *tfe.Handler {
	t.Helper()

	h, err := tfe.NewHandler(tfe.Config{
		Registry:      nil,
		Authenticator: twoTokenAuthenticator{}, Authorizer: allowAll(), AddressGate: nil,
		Logger: slog.New(slog.DiscardHandler), Namespaces: newTestNamespaces(t), Workspaces: ws, OutputChecker: nil,
		BaseURL: baseurl.Resolver{}, Audit: entries, OnAuditFailure: nil, DenialLimiter: nil, Gate: nil,
		MaxStateBytes: 0, Sessions: nil, SessionPolicy: nil, StateGuard: guard, Placer: testPlacer(), Pools: nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return h
}

// TestDeclareBindsTheLockToTheTokenThatTookIt takes the lock with token A of
// the subject, then declares from tokens of the same subject. Token A holds the
// lock and meets no guard. Token B gets 409 with the lock conflict that
// OpenTofu reads, one denied unit:write entry and no declare, before any guard
// runs. A token with no ID, such as a console session, is another token too.
// It fails when the lock stops recording the token, or when the declare
// compares the subject only.
func TestDeclareBindsTheLockToTheTokenThatTookIt(t *testing.T) {
	t.Parallel()

	limited := guardRefusals()[1]

	tests := []struct {
		name      string
		token     string
		wantCode  int
		wantGuard int
	}{
		{name: "the token that took the lock", token: "token-a", wantCode: http.StatusCreated, wantGuard: 0},
		{name: "another token of the same subject", token: "token-b", wantCode: http.StatusConflict, wantGuard: 0},
		{name: "a caller with no token ID", token: "token-session", wantCode: http.StatusConflict, wantGuard: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ws := lockedByWorkspaces{writeCounter: newWriteCounter(), holder: "tester", tokenID: "tok-a", jobID: ""}
			guard := newFakeGuard(limited.err)
			entries := newTestAudit()

			req := createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(1, "{}"))
			req.Header.Set("Authorization", "Bearer "+tc.token)

			rec := httptest.NewRecorder()
			newTwoTokenHandlerWithAudit(t, ws, guard, entries).ServeHTTP(rec, req)

			if rec.Code != tc.wantCode || len(guard.seen) != tc.wantGuard {
				t.Fatalf("declare answers %d with %d checks, want %d and %d: %s",
					rec.Code, len(guard.seen), tc.wantCode, tc.wantGuard, rec.Body)
			}

			if tc.wantCode == http.StatusConflict {
				checkBindingConflict(t, rec, entries, ws.count())
			}
		})
	}
}

// TestDeclareRefusesALockWithNoTokenID holds the lock with an empty token ID,
// as a lock that a console session or the bootstrap token took. A console
// session of the same subject declares. The lock names no one token, so the
// session does not pass as the holder: the full guard runs, refuses, and
// the route answers 403 with one denied audit entry and no declare. It fails
// when the holder check accepts an empty token ID.
func TestDeclareRefusesALockWithNoTokenID(t *testing.T) {
	t.Parallel()

	limited := guardRefusals()[1]
	ws := lockedByWorkspaces{writeCounter: newWriteCounter(), holder: "tester", tokenID: "", jobID: ""}
	guard := newFakeGuard(limited.err)
	entries := newTestAudit()

	req := createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(1, "{}"))
	req.Header.Set("Authorization", "Bearer token-session")

	rec := httptest.NewRecorder()
	newTwoTokenHandlerWithAudit(t, ws, guard, entries).ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden || len(guard.seen) != 1 || ws.count() != 0 {
		t.Fatalf("declare answers %d with %d checks and %d declares, want 403, 1 and 0: %s",
			rec.Code, len(guard.seen), ws.count(), rec.Body)
	}

	entries.mu.Lock()
	defer entries.mu.Unlock()

	var denied int

	for i := range entries.entries {
		if entries.entries[i].Outcome == audit.OutcomeDenied {
			denied++
		}
	}

	if denied != 1 {
		t.Fatalf("denied audit entries = %d, want 1: %+v", denied, entries.entries)
	}
}

// lockTakingWorkspaces keeps the lock that the lock route takes, with the
// token that the route passes to the workspace service.
type lockTakingWorkspaces struct {
	*writeCounter

	mu   *sync.Mutex
	lock *workspace.Lock
}

func (l lockTakingWorkspaces) LockForJobInCollection(
	ctx context.Context, _ workspace.ID, holder, reason, jobID string,
) (workspace.Workspace, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	*l.lock = workspace.Lock{
		LockedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), ID: "lock-1", Holder: holder, Reason: reason,
		TokenID: workspace.LockTokenFrom(ctx), JobID: jobID,
	}

	w, err := l.writeCounter.GetByID(ctx, "ws-test123")
	w.Lock = *l.lock

	return w, err
}

func (l lockTakingWorkspaces) GetByID(ctx context.Context, id workspace.ID) (workspace.Workspace, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	w, err := l.writeCounter.GetByID(ctx, id)
	w.Lock = *l.lock

	return w, err
}

// TestLockRouteStoresTheCallerToken takes the lock through the lock route with
// token A, then declares with token A and with token B of the same subject.
// Token A holds the lock and meets no guard. Token B gets 409 before any
// guard runs. It fails when the lock route stops passing the token of the caller to
// the workspace service.
func TestLockRouteStoresTheCallerToken(t *testing.T) {
	t.Parallel()

	limited := guardRefusals()[1]

	tests := []struct {
		name      string
		token     string
		wantCode  int
		wantGuard int
	}{
		{name: "the token that took the lock", token: "token-a", wantCode: http.StatusCreated, wantGuard: 0},
		{name: "another token of the same subject", token: "token-b", wantCode: http.StatusConflict, wantGuard: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ws := lockTakingWorkspaces{writeCounter: newWriteCounter(), mu: &sync.Mutex{}, lock: &workspace.Lock{
				LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: "",
			}}
			// The guard lets the lock request pass and refuses the declare of
			// another token, so the declare check is the only refusal.
			guard := newFakeGuard(nil)
			h := newTwoTokenHandler(t, ws, guard)

			lockReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
				"/api/v2/workspaces/ws-test123/actions/lock", strings.NewReader(`{"reason":"apply"}`))
			lockReq.Header.Set("Authorization", "Bearer token-a")
			lockReq.Header.Set("Content-Type", "application/vnd.api+json")

			lockRec := httptest.NewRecorder()
			h.ServeHTTP(lockRec, lockReq)

			if lockRec.Code != http.StatusOK {
				t.Fatalf("lock answers %d, want 200: %s", lockRec.Code, lockRec.Body)
			}

			guard.mu.Lock()
			guard.err = limited.err
			guard.seen = nil
			guard.mu.Unlock()

			req := createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(1, "{}"))
			req.Header.Set("Authorization", "Bearer "+tc.token)

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			guard.mu.Lock()
			seen := len(guard.seen)
			guard.mu.Unlock()

			if rec.Code != tc.wantCode || seen != tc.wantGuard {
				t.Fatalf("declare answers %d with %d checks, want %d and %d: %s",
					rec.Code, seen, tc.wantCode, tc.wantGuard, rec.Body)
			}
		})
	}
}

// TestDeclareBindsTheLockToTheJobThatTookIt holds locks that each name one
// binding and declares from callers of one subject. A job token passes only
// when the lock names its own job. Another job of the subject and an access
// token under a bound lock get 409 with one denied audit entry and no declare,
// before any guard runs. A lock that names no token and no job keeps the
// subject rule: the caller meets the full guard, which refuses with 403. It
// fails when the holder check accepts an empty job ID, ignores the job ID, or
// stops reading the token ID of an access token.
func TestDeclareBindsTheLockToTheJobThatTookIt(t *testing.T) {
	t.Parallel()

	limited := guardRefusals()[1]

	tests := []struct {
		name      string
		tokenID   string
		jobID     string
		caller    string
		wantCode  int
		wantGuard int
	}{
		{
			name: "the job that took the lock", tokenID: "", jobID: "job-a", caller: "token-job-a",
			wantCode: http.StatusCreated, wantGuard: 0,
		},
		{
			name: "another job of the same subject", tokenID: "", jobID: "job-a", caller: "token-job",
			wantCode: http.StatusConflict, wantGuard: 0,
		},
		{
			name: "an access token under a job lock", tokenID: "", jobID: "job-a", caller: "token-a",
			wantCode: http.StatusConflict, wantGuard: 0,
		},
		{
			name: "a job token under an access token lock", tokenID: "tok-a", jobID: "", caller: "token-job-a",
			wantCode: http.StatusConflict, wantGuard: 0,
		},
		{
			name: "a job token under a lock with no binding", tokenID: "", jobID: "", caller: "token-job-a",
			wantCode: http.StatusConflict, wantGuard: 0,
		},
		{
			name: "a session under a job lock", tokenID: "", jobID: "job-a", caller: "token-session",
			wantCode: http.StatusConflict, wantGuard: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ws := lockedByWorkspaces{
				writeCounter: newWriteCounter(), holder: "tester", tokenID: tc.tokenID, jobID: tc.jobID,
			}
			guard := newFakeGuard(limited.err)
			entries := newTestAudit()

			req := createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(1, "{}"))
			req.Header.Set("Authorization", "Bearer "+tc.caller)

			rec := httptest.NewRecorder()
			newTwoTokenHandlerWithAudit(t, ws, guard, entries).ServeHTTP(rec, req)

			if rec.Code != tc.wantCode || len(guard.seen) != tc.wantGuard {
				t.Fatalf("declare answers %d with %d checks, want %d and %d: %s",
					rec.Code, len(guard.seen), tc.wantCode, tc.wantGuard, rec.Body)
			}

			if tc.wantCode == http.StatusCreated {
				return
			}

			if tc.wantCode == http.StatusConflict {
				checkBindingConflict(t, rec, entries, ws.count())

				return
			}

			denied := countDeniedEntries(entries)

			if denied != 1 || ws.count() != 0 {
				t.Fatalf("denied entries = %d, declares = %d, want 1 and 0", denied, ws.count())
			}
		})
	}
}

// TestLockRouteStoresTheCallerJob takes the lock through the lock route with a
// job token of job A, then declares with job A and with job B of the same
// subject. Job A holds the lock and meets no guard. Job B gets 409 before any
// guard runs. It fails when the lock route stops passing the job of the caller
// to the workspace service.
func TestLockRouteStoresTheCallerJob(t *testing.T) {
	t.Parallel()

	limited := guardRefusals()[1]

	tests := []struct {
		name      string
		token     string
		wantCode  int
		wantGuard int
	}{
		{name: "the job that took the lock", token: "token-job-a", wantCode: http.StatusCreated, wantGuard: 0},
		{name: "another job of the same subject", token: "token-job", wantCode: http.StatusConflict, wantGuard: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ws := lockTakingWorkspaces{writeCounter: newWriteCounter(), mu: &sync.Mutex{}, lock: &workspace.Lock{
				LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: "",
			}}
			guard := newFakeGuard(nil)
			h := newTwoTokenHandler(t, ws, guard)

			lockReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
				"/api/v2/workspaces/ws-test123/actions/lock", strings.NewReader(`{"reason":"apply"}`))
			lockReq.Header.Set("Authorization", "Bearer token-job-a")
			lockReq.Header.Set("Content-Type", "application/vnd.api+json")

			lockRec := httptest.NewRecorder()
			h.ServeHTTP(lockRec, lockReq)

			if lockRec.Code != http.StatusOK {
				t.Fatalf("lock answers %d, want 200: %s", lockRec.Code, lockRec.Body)
			}

			guard.mu.Lock()
			guard.err = limited.err
			guard.seen = nil
			guard.mu.Unlock()

			req := createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(1, "{}"))
			req.Header.Set("Authorization", "Bearer "+tc.token)

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			guard.mu.Lock()
			seen := len(guard.seen)
			guard.mu.Unlock()

			if rec.Code != tc.wantCode || seen != tc.wantGuard {
				t.Fatalf("declare answers %d with %d checks, want %d and %d: %s",
					rec.Code, seen, tc.wantCode, tc.wantGuard, rec.Body)
			}
		})
	}
}

// TestDeclareRefusesALockOfAnotherSubject holds a lock of another subject that
// names the token and the job of the caller. The binding matches and the
// subject does not, so the caller meets the full guard, which refuses with 403.
// It fails when the holder check stops comparing the subject.
func TestDeclareRefusesALockOfAnotherSubject(t *testing.T) {
	t.Parallel()

	limited := guardRefusals()[1]

	for _, caller := range []string{"token-a", "token-job-a"} {
		t.Run(caller, func(t *testing.T) {
			t.Parallel()

			ws := lockedByWorkspaces{
				writeCounter: newWriteCounter(),
				holder:       "someone-else",
				tokenID:      "tok-a",
				jobID:        "job-a",
			}
			guard := newFakeGuard(limited.err)

			req := createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(1, "{}"))
			req.Header.Set("Authorization", "Bearer "+caller)

			rec := httptest.NewRecorder()
			newTwoTokenHandler(t, ws, guard).ServeHTTP(rec, req)

			if rec.Code != http.StatusForbidden || len(guard.seen) != 1 || ws.count() != 0 {
				t.Fatalf("declare answers %d with %d checks and %d declares, want 403, 1 and 0: %s",
					rec.Code, len(guard.seen), ws.count(), rec.Body)
			}
		})
	}
}

// checkBindingConflict checks a declare that a bound lock of another token or
// job refused: 409 with the lock conflict that go-tfe parses, one denied
// unit:write entry with the reason of the binding, and no declare.
func checkBindingConflict(t *testing.T, rec *httptest.ResponseRecorder, entries *testAudit, declares int) {
	t.Helper()

	if !strings.Contains(rec.Body.String(), "is locked by User tester") {
		t.Fatalf("body = %s, want the lock conflict of the holder", rec.Body)
	}

	if declares != 0 {
		t.Fatalf("declares = %d, want none", declares)
	}

	entries.mu.Lock()
	defer entries.mu.Unlock()

	var denied int

	for i := range entries.entries {
		e := entries.entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Action == string(identity.ActionUnitWrite) &&
			strings.HasPrefix(e.Reason, "the lock was taken with another token or job") {
			denied++
		}
	}

	if denied != 1 || len(entries.entries) != 1 {
		t.Fatalf("entries = %+v, want one denied unit:write entry of the binding", entries.entries)
	}
}

// bindingServiceWorkspaces holds a lock of tester with the stored token
// lockToken. Its declare keeps the token that the context names, and answers
// err.
type bindingServiceWorkspaces struct {
	lockedByWorkspaces

	mu     *sync.Mutex
	tokens *[]string
	err    error
}

func (b bindingServiceWorkspaces) BeginStateInCollection(
	ctx context.Context, id workspace.ID, holder string, in workspace.NewState, auth workspace.Authority,
) (workspace.PendingState, error) {
	b.mu.Lock()
	*b.tokens = append(*b.tokens, workspace.LockTokenFrom(ctx))
	b.mu.Unlock()

	if b.err != nil {
		return workspace.PendingState{}, b.err
	}

	return b.lockedByWorkspaces.BeginStateInCollection(ctx, id, holder, in, auth)
}

// TestDeclarePassesTheTokenOfTheCaller proves that the handler names the
// stored token of the caller to the workspace service, so the service checks
// the binding of the lock again. It fails when the handler stops passing the
// token: the service then sees a caller with no token and refuses the holder.
func TestDeclarePassesTheTokenOfTheCaller(t *testing.T) {
	t.Parallel()

	tokens := []string{}
	ws := bindingServiceWorkspaces{
		writeCounter: newWriteCounter(), holder: "tester", tokenID: "tok-a", jobID: "",
		mu: &sync.Mutex{}, tokens: &tokens, err: nil,
	}

	req := createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(1, "{}"))
	req.Header.Set("Authorization", "Bearer token-a")

	rec := httptest.NewRecorder()
	newTwoTokenHandler(t, ws, newFakeGuard(nil)).ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated || len(tokens) != 1 || tokens[0] != "tok-a" {
		t.Fatalf("declare answers %d with tokens %q, want 201 and [tok-a]: %s", rec.Code, tokens, rec.Body)
	}
}

// TestDeclareAuditsTheBindingRefusalOfTheService makes the workspace service
// refuse a declare with ErrLockTokenMismatch while the handler sees the lock
// of the caller, as when the lock changed between the two reads. The declare
// answers 409 with the lock conflict and writes one denied unit:write entry.
// It fails when the handler stops writing the entry of a refusal of the
// service.
func TestDeclareAuditsTheBindingRefusalOfTheService(t *testing.T) {
	t.Parallel()

	tokens := []string{}
	ws := bindingServiceWorkspaces{
		writeCounter: newWriteCounter(), holder: "tester", tokenID: "tok-a", jobID: "",
		mu: &sync.Mutex{}, tokens: &tokens,
		err: fmt.Errorf("new state for acme/web: %w", workspace.ErrLockTokenMismatch),
	}
	entries := newTestAudit()

	req := createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(1, "{}"))
	req.Header.Set("Authorization", "Bearer token-a")

	rec := httptest.NewRecorder()
	newTwoTokenHandlerWithAudit(t, ws, newFakeGuard(nil), entries).ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "workspace is locked") {
		t.Fatalf("declare answers %d, want 409 with the lock conflict: %s", rec.Code, rec.Body)
	}

	entries.mu.Lock()
	defer entries.mu.Unlock()

	denied := 0

	for i := range entries.entries {
		e := entries.entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Action == string(identity.ActionUnitWrite) &&
			strings.HasPrefix(e.Reason, "the lock was taken with another token or job") {
			denied++
		}
	}

	if denied != 1 {
		t.Fatalf("entries = %+v, want one denied unit:write entry of the binding", entries.entries)
	}
}

// bindingRestoreWorkspaces holds a lock of tester that names the token
// lockToken and the job lockJob. Its restore keeps the token that the context
// names, and answers err, or the restore of the stub when err is nil.
type bindingRestoreWorkspaces struct {
	lockedByWorkspaces

	mu     *sync.Mutex
	tokens *[]string
	err    error
}

func (b bindingRestoreWorkspaces) Restore(
	ctx context.Context, id workspace.ID, from workspace.StateVersionID, by string, e audit.Entry,
) (workspace.StateVersion, error) {
	if err := b.restored(ctx); err != nil {
		return workspace.StateVersion{}, err
	}

	return b.lockedByWorkspaces.Restore(ctx, id, from, by, e)
}

func (b bindingRestoreWorkspaces) RestoreExpecting(
	ctx context.Context, id workspace.ID, from workspace.StateVersionID, by string, want workspace.ExpectedRestore,
) (workspace.StateVersion, error) {
	if err := b.restored(ctx); err != nil {
		return workspace.StateVersion{}, err
	}

	return b.lockedByWorkspaces.RestoreExpecting(ctx, id, from, by, want)
}

func (b bindingRestoreWorkspaces) restored(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	*b.tokens = append(*b.tokens, workspace.LockTokenFrom(ctx))

	return b.err
}

// TestRestoreUnderABoundLockNeedsItsTokenOrJob restores a state version
// under a lock that names the token or the job that took it, from callers of
// the same subject. The workspace service accepts each restore, so the
// handler is the only check. Only that token or that job restores, and the
// handler names the token to the service. Each other caller gets 409 with
// the lock conflict, one denied unit:write entry, no guard check and no
// restore. A lock that stores no token and no job keeps the subject rule. It
// fails when the restore handler stops comparing the binding of the lock or
// stops passing the token.
func TestRestoreUnderABoundLockNeedsItsTokenOrJob(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, lockToken, lockJob, caller string
		refused                          bool
	}{
		{name: "the token that took the lock", lockToken: "tok-a", lockJob: "", caller: "token-a", refused: false},
		{name: "another token of the subject", lockToken: "tok-a", lockJob: "", caller: "token-b", refused: true},
		{name: "a caller with no token ID", lockToken: "tok-a", lockJob: "", caller: "token-session", refused: true},
		{name: "the job that took the lock", lockToken: "", lockJob: "job-a", caller: "token-job-a", refused: false},
		{name: "another job of the subject", lockToken: "", lockJob: "job-a", caller: "token-job", refused: true},
		{name: "an access token under a job lock", lockToken: "", lockJob: "job-a", caller: "token-a", refused: true},
		{name: "a lock with no binding", lockToken: "", lockJob: "", caller: "token-b", refused: false},
		{name: "a job under a lock with no binding", lockToken: "", lockJob: "", caller: "token-job-a", refused: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tokens := []string{}
			ws := bindingRestoreWorkspaces{
				writeCounter: newWriteCounter(), holder: "tester", tokenID: tc.lockToken, jobID: tc.lockJob,
				mu: &sync.Mutex{}, tokens: &tokens, err: nil,
			}
			guard := newFakeGuard(nil)
			entries := newTestAudit()

			req := restoreRequest(t, "sv-test123")
			req.Header.Set("Authorization", "Bearer "+tc.caller)

			rec := httptest.NewRecorder()
			newTwoTokenHandlerWithAudit(t, ws, guard, entries).ServeHTTP(rec, req)

			if !tc.refused {
				want := map[string]string{"token-a": "tok-a", "token-b": "tok-b", "token-job-a": ""}[tc.caller]
				if rec.Code != http.StatusOK || len(tokens) != 1 || tokens[0] != want {
					t.Fatalf(
						"restore answers %d with tokens %q, want 200 and [%q]: %s",
						rec.Code,
						tokens,
						want,
						rec.Body,
					)
				}

				return
			}

			if rec.Code != http.StatusConflict || len(tokens) != 0 || len(guard.seen) != 0 {
				t.Fatalf("restore answers %d with %d restores and %d checks, want 409 and none: %s",
					rec.Code, len(tokens), len(guard.seen), rec.Body)
			}

			checkBindingConflict(t, rec, entries, 0)
		})
	}
}

// TestRestoreAuditsTheBindingRefusalOfTheService makes the workspace service
// refuse a restore with ErrLockTokenMismatch while the handler sees the lock
// of the caller. The restore answers 409 and writes one denied unit:write
// entry. It fails when the handler stops writing the entry of a refusal of
// the service.
func TestRestoreAuditsTheBindingRefusalOfTheService(t *testing.T) {
	t.Parallel()

	tokens := []string{}
	ws := bindingRestoreWorkspaces{
		writeCounter: newWriteCounter(), holder: "tester", tokenID: "tok-a", jobID: "",
		mu: &sync.Mutex{}, tokens: &tokens,
		err: fmt.Errorf("restore ws-test123: %w", workspace.ErrLockTokenMismatch),
	}
	entries := newTestAudit()

	req := restoreRequest(t, "sv-test123")
	req.Header.Set("Authorization", "Bearer token-a")

	rec := httptest.NewRecorder()
	newTwoTokenHandlerWithAudit(t, ws, newFakeGuard(nil), entries).ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("restore answers %d, want 409: %s", rec.Code, rec.Body)
	}

	entries.mu.Lock()
	defer entries.mu.Unlock()

	denied := 0

	for i := range entries.entries {
		e := entries.entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Action == string(identity.ActionUnitWrite) &&
			strings.HasPrefix(e.Reason, "the lock was taken with another token or job") {
			denied++
		}
	}

	if denied != 1 {
		t.Fatalf("entries = %+v, want one denied unit:write entry of the binding", entries.entries)
	}
}

// failingSecondReadWorkspaces answers the first GetByID, which resolves the
// unit of the restore route, and fails each later GetByID: the read of the
// workspace for the binding check of the lock.
type failingSecondReadWorkspaces struct {
	bindingRestoreWorkspaces

	reads *int
}

func (f failingSecondReadWorkspaces) GetByID(ctx context.Context, id workspace.ID) (workspace.Workspace, error) {
	f.mu.Lock()
	*f.reads++
	n := *f.reads
	f.mu.Unlock()

	if n > 1 {
		return workspace.Workspace{}, errStoreDown
	}

	return f.bindingRestoreWorkspaces.GetByID(ctx, id)
}

// TestRestoreFailsClosedWhenTheLockReadFails makes the read of the workspace
// for the binding check fail. The restore is refused with no restore and no
// guard check. It fails when the restore handler goes on after a failed read.
func TestRestoreFailsClosedWhenTheLockReadFails(t *testing.T) {
	t.Parallel()

	tokens := []string{}
	reads := 0
	ws := failingSecondReadWorkspaces{
		writeCounter: newWriteCounter(), holder: "tester", tokenID: "tok-a", jobID: "",
		mu: &sync.Mutex{}, tokens: &tokens, err: nil,
		reads: &reads,
	}
	guard := newFakeGuard(nil)

	req := restoreRequest(t, "sv-test123")
	req.Header.Set("Authorization", "Bearer token-b")

	rec := httptest.NewRecorder()
	newTwoTokenHandler(t, ws, guard).ServeHTTP(rec, req)

	if rec.Code < http.StatusBadRequest || len(tokens) != 0 || len(guard.seen) != 0 {
		t.Fatalf("restore answers %d with %d restores and %d checks, want an error and none: %s",
			rec.Code, len(tokens), len(guard.seen), rec.Body)
	}

	if reads < 2 {
		t.Fatalf("GetByID ran %d times, want the read of the binding check too", reads)
	}
}

// forceUnlockUnderALock shows the lock lock, and records each force-unlock.
type forceUnlockUnderALock struct {
	recordingForceUnlock

	lock workspace.Lock
}

func (f forceUnlockUnderALock) GetByID(_ context.Context, id workspace.ID) (workspace.Workspace, error) {
	w, err := stubWorkspaceByID(id)
	w.Lock = f.lock

	return w, err
}

// TestForceUnlockByAJobKeepsTheLockOfAnotherJob sends a force-unlock. A job
// never ends a lock that does not name it, whoever holds the lock: 403 with the
// holder and the way out, one denied entry and no call of the service. The last row lets the service refuse alone,
// and the entry is there too. A person passes. It fails when the handler stops
// comparing the job, or stops writing the entry.
func TestForceUnlockByAJobKeepsTheLockOfAnotherJob(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, holder, lockJob, caller string
		err                           error
		calls                         int
		refused                       bool
	}{
		{
			name:    "another job",
			holder:  "tester",
			lockJob: "job-b",
			caller:  "token-job-a",
			err:     nil,
			calls:   0,
			refused: true,
		},
		{
			name:    "a job of another person",
			holder:  "bob",
			lockJob: "job-b",
			caller:  "token-job-a",
			err:     nil,
			calls:   0,
			refused: true,
		},
		{
			name:    "the person of the job",
			holder:  "tester",
			lockJob: "",
			caller:  "token-job-a",
			err:     nil,
			calls:   0,
			refused: true,
		},
		{
			name:    "another person",
			holder:  "bob",
			lockJob: "",
			caller:  "token-job-a",
			err:     nil,
			calls:   0,
			refused: true,
		},
		{
			name: "no job and a lock of no job", holder: "tester", lockJob: "", caller: "token-no-job",
			err: nil, calls: 0, refused: true,
		},
		{
			name:    "the job of the lock",
			holder:  "tester",
			lockJob: "job-a",
			caller:  "token-job-a",
			err:     nil,
			calls:   1,
			refused: false,
		},
		{name: "a person", holder: "tester", lockJob: "job-b", caller: "token-a", err: nil, calls: 1, refused: false},
		{
			name: "a refusal of the service", holder: "tester", lockJob: "job-a", caller: "token-job-a",
			err: workspace.ErrLockTokenMismatch, calls: 1, refused: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ws := forceUnlockUnderALock{
				recordingForceUnlock: newRecordingForceUnlock(tc.err),
				lock: workspace.Lock{
					LockedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), ID: "lock-1",
					Holder: tc.holder, Reason: "", TokenID: "", JobID: tc.lockJob,
				},
			}
			entries := newTestAudit()

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, forceUnlockTarget, http.NoBody)
			req.Header.Set("Authorization", "Bearer "+tc.caller)

			rec := httptest.NewRecorder()
			newTwoTokenHandlerWithAudit(t, ws, newFakeGuard(nil), entries).ServeHTTP(rec, req)

			want, wantDenied := http.StatusOK, 0
			if tc.refused {
				want, wantDenied = http.StatusForbidden, 1
			}

			if calls := len(ws.recorded()); rec.Code != want || calls != tc.calls {
				t.Fatalf("force-unlock answers %d with %d calls, want %d and %d: %s",
					rec.Code, calls, want, tc.calls, rec.Body)
			}

			if got := forceUnlockDenials(entries); got != wantDenied {
				t.Fatalf("denied entries = %d, want %d", got, wantDenied)
			}

			if tc.refused {
				checkJobUnlockText(t, rec, tc.holder)
			}
		})
	}
}

// checkJobUnlockText checks that a refused unlock of a job names the holder in
// the words that go-tfe parses, and says who ends the lock.
func checkJobUnlockText(t *testing.T, rec *httptest.ResponseRecorder, holder string) {
	t.Helper()

	want := "is locked by User " + holder + ". " + tofuunit.JobUnlockText
	if !strings.Contains(rec.Body.String(), want) || !strings.Contains(rec.Body.String(), errcode.AccessDenied) {
		t.Fatalf("answer %s, want the text %q", rec.Body, want)
	}
}

// allowingUnlock holds a lock and accepts each unlock, as if the check of the
// service is absent. It counts the calls.
type allowingUnlock struct {
	stubWorkspaces

	calls   *atomic.Int64
	readErr error
	lock    workspace.Lock
}

func (w allowingUnlock) GetByID(_ context.Context, id workspace.ID) (workspace.Workspace, error) {
	if w.readErr != nil {
		return workspace.Workspace{}, w.readErr
	}

	ws, err := stubWorkspaceByID(id)
	ws.Lock = w.lock

	return ws, err
}

func (w allowingUnlock) Unlock(_ context.Context, id workspace.ID, _ string) (workspace.Workspace, error) {
	w.calls.Add(1)

	return stubWorkspaceByID(id)
}

// TestUnlockByAJobNeedsItsOwnLock sends an unlock while the service accepts each
// one, so the handler is the only check. A job ends only a lock that names its
// job: each other lock gives 403 with the holder and the way out, one denied
// entry and no call of the service. A failed read calls no service. It fails
// when the handler stops comparing the job.
func TestUnlockByAJobNeedsItsOwnLock(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, holder, lockJob, caller string
		readErr                       error
		want                          int
	}{
		{"another job", "tester", "job-b", "token-job-a", nil, http.StatusForbidden},
		{"a job of another person", "bob", "job-b", "token-job-a", nil, http.StatusForbidden},
		{"the person of the job", "tester", "", "token-job-a", nil, http.StatusForbidden},
		{"another person", "bob", "", "token-job-a", nil, http.StatusForbidden},
		{"no job and a lock of no job", "tester", "", "token-no-job", nil, http.StatusForbidden},
		{"a failed read", "tester", "job-a", "token-job-a", errAuditBoom, http.StatusInternalServerError},
		{"the job of the lock", "tester", "job-a", "token-job-a", nil, http.StatusOK},
		{"a person", "tester", "job-b", "token-a", nil, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ws := allowingUnlock{
				stubWorkspaces: stubWorkspaces{}, calls: new(atomic.Int64), readErr: tc.readErr,
				lock: workspace.Lock{
					LockedAt: stubWorkspaceTime(), ID: "lock-1", Holder: tc.holder,
					Reason: "", TokenID: "", JobID: tc.lockJob,
				},
			}
			entries := newTestAudit()

			req := httptest.NewRequestWithContext(
				t.Context(), http.MethodPost, "/api/v2/workspaces/ws-test123/actions/unlock", http.NoBody,
			)
			req.Header.Set("Authorization", "Bearer "+tc.caller)

			rec := httptest.NewRecorder()
			newTwoTokenHandlerWithAudit(t, ws, newFakeGuard(nil), entries).ServeHTTP(rec, req)

			wantCalls := int64(0)
			if tc.want == http.StatusOK {
				wantCalls = 1
			}

			if calls := ws.calls.Load(); rec.Code != tc.want || calls != wantCalls {
				t.Fatalf("unlock answers %d with %d calls, want %d and %d: %s",
					rec.Code, calls, tc.want, wantCalls, rec.Body)
			}

			if tc.want == http.StatusForbidden {
				checkUnlockDenials(t, entries)
				checkJobUnlockText(t, rec, tc.holder)
			}
		})
	}
}

// checkUnlockDenials checks that entries holds one denied unit:write entry of
// the lock binding, and no other entry.
func checkUnlockDenials(t *testing.T, entries *testAudit) {
	t.Helper()

	entries.mu.Lock()
	defer entries.mu.Unlock()

	if len(entries.entries) != 1 {
		t.Fatalf("entries = %+v, want one", entries.entries)
	}

	e := &entries.entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Action != string(identity.ActionUnitWrite) ||
		!strings.HasPrefix(e.Reason, "the lock was taken with another token or job") {
		t.Fatalf("entry = %+v, want a denied unit:write entry of the binding", e)
	}
}

// TestUnlockByAJobNamesTheWayOut lets the service refuse the unlock of a job.
// The answer is 403 with the holder and the way out, and one denied entry.
// It fails when the handler answers a job as it answers another token.
func TestUnlockByAJobNamesTheWayOut(t *testing.T) {
	t.Parallel()

	entries := newTestAudit()
	ws := &lockTokenWorkspaces{stubWorkspaces: stubWorkspaces{}, mu: sync.Mutex{}, passed: nil}

	req := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/api/v2/workspaces/ws-test123/actions/unlock", http.NoBody,
	)
	req.Header.Set("Authorization", "Bearer token-job-a")

	rec := httptest.NewRecorder()
	newTwoTokenHandlerWithAudit(t, ws, newFakeGuard(nil), entries).ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}

	checkBindingConflict(t, rec, entries, 0)
	checkJobUnlockText(t, rec, "tester")
}

// forceUnlockDenials counts the denied unit:write-forced entries of a job that
// did not take the lock.
func forceUnlockDenials(entries *testAudit) int {
	entries.mu.Lock()
	defer entries.mu.Unlock()

	denied := 0

	for i := range entries.entries {
		e := &entries.entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Action == string(identity.ActionUnitWriteForced) &&
			strings.HasPrefix(e.Reason, "the lock does not name the job of the token") {
			denied++
		}
	}

	return denied
}
