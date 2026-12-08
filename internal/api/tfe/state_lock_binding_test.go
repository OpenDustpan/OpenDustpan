package tfe_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/pkg/identity"
)

// twoTokenAuthenticator knows two tokens of one subject. Each token is a
// stored access token with its own ID, so each can have its own access limit.
type twoTokenAuthenticator struct{}

func (twoTokenAuthenticator) AuthenticateToken(_ context.Context, raw string) (identity.Principal, error) {
	ids := map[string]string{"token-a": "tok-a", "token-b": "tok-b", "token-session": ""}

	id, ok := ids[raw]
	if !ok {
		return identity.Principal{}, identity.ErrUnauthenticated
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

	h, err := tfe.NewHandler(tfe.Config{
		Registry:      nil,
		Authenticator: twoTokenAuthenticator{}, Authorizer: allowAll(), AddressGate: nil,
		Logger: slog.New(slog.DiscardHandler), Namespaces: newTestNamespaces(t), Workspaces: ws, OutputChecker: nil,
		BaseURL: baseurl.Resolver{}, Audit: newTestAudit(), OnAuditFailure: nil, DenialLimiter: nil, Gate: nil,
		MaxStateBytes: 0, Sessions: nil, SessionPolicy: nil, StateGuard: guard, Placer: testPlacer(), Pools: nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return h
}

// TestDeclareBindsTheLockToTheTokenThatTookIt takes the lock with token A of
// the subject, then declares from tokens of the same subject. Token A holds the
// lock and meets no guard. Token B has its own access limit, so it meets the
// guard and gets 403 gate.limited with no declare. A token with no ID, such as
// a console session, is another token too. It fails when the lock stops
// recording the token, or when the declare compares the subject only.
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
		{name: "another token of the same subject", token: "token-b", wantCode: http.StatusForbidden, wantGuard: 1},
		{name: "a caller with no token ID", token: "token-session", wantCode: http.StatusForbidden, wantGuard: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ws := lockedByWorkspaces{writeCounter: newWriteCounter(), holder: "tester", tokenID: "tok-a"}
			guard := newFakeGuard(limited.err)

			req := createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(1, "{}"))
			req.Header.Set("Authorization", "Bearer "+tc.token)

			rec := httptest.NewRecorder()
			newTwoTokenHandler(t, ws, guard).ServeHTTP(rec, req)

			if rec.Code != tc.wantCode || len(guard.seen) != tc.wantGuard {
				t.Fatalf("declare answers %d with %d checks, want %d and %d: %s",
					rec.Code, len(guard.seen), tc.wantCode, tc.wantGuard, rec.Body)
			}

			if tc.wantCode == http.StatusForbidden &&
				(!strings.Contains(rec.Body.String(), "gate.limited") || ws.count() != 0) {
				t.Fatalf("body = %s with %d declares, want gate.limited and none", rec.Body, ws.count())
			}
		})
	}
}
