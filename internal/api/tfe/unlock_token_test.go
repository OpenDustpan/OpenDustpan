package tfe_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// tokenIDAuthenticator accepts a token "tok-<name>" as the subject "tester"
// with the stored token ID "tok-<name>": two tokens of one subject.
type tokenIDAuthenticator struct{}

func (tokenIDAuthenticator) AuthenticateToken(_ context.Context, raw string) (identity.Principal, error) {
	if !strings.HasPrefix(raw, "tok-") {
		return identity.Principal{}, identity.ErrUnauthenticated
	}

	return identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject:        "tester",
		DisplayName:    "Tester",
		Admin:          false,
		TokenID:        raw,
		TokenExpiresAt: time.Time{},
		Kind:           "",
		Credential:     "",
		JobID:          "",
	}, nil
}

// lockTokenWorkspaces holds one lock that the token "tok-a" took. It refuses
// an unlock of another token as the workspace service does, and it records
// the token that the handler passed.
type lockTokenWorkspaces struct {
	stubWorkspaces

	mu     sync.Mutex
	passed []string
}

func (w *lockTokenWorkspaces) Unlock(ctx context.Context, _ workspace.ID, _ string) (workspace.Workspace, error) {
	token := workspace.LockTokenFrom(ctx)

	w.mu.Lock()
	w.passed = append(w.passed, token)
	w.mu.Unlock()

	var none workspace.Workspace

	if token == "tok-a" {
		return none, nil
	}

	// "tok-s" stands for a refusal by subject: the service refuses before it
	// compares the token, so the error is not a token mismatch.
	refusal := workspace.ErrLockTokenMismatch
	if token == "tok-s" {
		refusal = workspace.ErrLockedByOther
	}

	return none, &workspace.LockRefusedError{
		Lock: workspace.Lock{
			LockedAt: stubWorkspaceTime(), ID: "lock-a", Holder: "tester", Reason: "", TokenID: "tok-a", JobID: "",
		},
		Err: refusal,
	}
}

// TestUnlockByAnotherTokenIsRefusedAndAudited proves the handler names the
// token of the caller to the service, answers 409 for a token that did not take
// the lock, and writes one denied entry. The test fails when the handler stops
// passing the token (the service then cannot tell the callers apart) or stops
// writing the entry.
func TestUnlockByAnotherTokenIsRefusedAndAudited(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		token      string
		wantStatus int
		wantDenied int
	}{
		{name: "the token that locked", token: "tok-a", wantStatus: http.StatusOK, wantDenied: 0},
		{name: "another token of the subject", token: "tok-b", wantStatus: http.StatusConflict, wantDenied: 1},
		// A refusal by subject is not a token refusal: no "another token or job" entry.
		{name: "a refusal by subject", token: "tok-s", wantStatus: http.StatusConflict, wantDenied: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkTokenUnlock(t, tc.token, tc.wantStatus, tc.wantDenied)
		})
	}
}

// checkTokenUnlock sends one unlock with the token and checks the answer, the
// token that reaches the service and the denied entries.
func checkTokenUnlock(t *testing.T, token string, wantStatus, wantDenied int) {
	t.Helper()

	workspaces := &lockTokenWorkspaces{stubWorkspaces: stubWorkspaces{}, mu: sync.Mutex{}, passed: nil}
	entries := &memAuditStore{entries: nil, err: nil, mu: sync.Mutex{}}

	handler := newTokenUnlockHandler(t, workspaces, entries)

	req := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/api/v2/workspaces/ws-test123/actions/unlock", strings.NewReader(`{"data":{}}`),
	)
	req.Header.Set("Authorization", "Bearer "+token)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d: %s", rec.Code, wantStatus, rec.Body.String())
	}

	if len(workspaces.passed) != 1 || workspaces.passed[0] != token {
		t.Fatalf("token passed to the service = %q, want [%q]", workspaces.passed, token)
	}

	denied := deniedEntries(entries)
	if len(denied) != wantDenied {
		t.Fatalf("denied entries = %+v, want %d", denied, wantDenied)
	}

	if wantDenied == 1 &&
		(denied[0].Action != string(identity.ActionUnitWrite) || denied[0].Outcome != audit.OutcomeDenied) {
		t.Fatalf("denied entry = %+v, want a denied %s entry", denied[0], identity.ActionUnitWrite)
	}
}

// newTokenUnlockHandler returns a handler over workspaces that authenticates
// the tokens of tokenIDAuthenticator and writes audit entries to entries.
func newTokenUnlockHandler(t *testing.T, workspaces tfe.WorkspaceService, entries *memAuditStore) *tfe.Handler {
	t.Helper()

	handler, err := tfe.NewHandler(tfe.Config{
		Registry:       nil,
		Authenticator:  tokenIDAuthenticator{},
		Authorizer:     allowAll(),
		AddressGate:    nil,
		Logger:         slog.New(slog.DiscardHandler),
		Namespaces:     newTestNamespaces(t),
		Workspaces:     workspaces,
		OutputChecker:  nil,
		BaseURL:        baseurl.Resolver{},
		Audit:          entries,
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

// restoreLockWorkspaces refuses each unlock, as the workspace service does under
// the lock of a restore.
type restoreLockWorkspaces struct{ stubWorkspaces }

func (restoreLockWorkspaces) Unlock(context.Context, workspace.ID, string) (workspace.Workspace, error) {
	var none workspace.Workspace

	return none, &workspace.LockRefusedError{
		Lock: workspace.NewRestoreLock(stubWorkspaceTime(), "rst-1", "job-a"), Err: workspace.ErrLockedByOther,
	}
}

// TestUnlockOfTheLockOfARestoreIsAudited proves that an unlock without force
// gets 409 with the holder, and one denied entry that says what ends the lock.
func TestUnlockOfTheLockOfARestoreIsAudited(t *testing.T) {
	t.Parallel()

	entries := &memAuditStore{entries: nil, err: nil, mu: sync.Mutex{}}
	handler := newTokenUnlockHandler(t, restoreLockWorkspaces{stubWorkspaces: stubWorkspaces{}}, entries)

	req := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/api/v2/workspaces/ws-test123/actions/unlock", strings.NewReader(`{"data":{}}`),
	)
	req.Header.Set("Authorization", "Bearer tok-a")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), workspace.RestoreLockHolder) {
		t.Fatalf("answer = %d %s, want 409 with the holder", rec.Code, rec.Body)
	}

	denied := deniedEntries(entries)
	if len(denied) != 1 || denied[0].Action != string(identity.ActionUnitWrite) ||
		!strings.HasPrefix(denied[0].Reason, "a restore set the lock: only a force-unlock ends it") {
		t.Fatalf("denied entries = %+v, want one that names the force-unlock", denied)
	}
}
