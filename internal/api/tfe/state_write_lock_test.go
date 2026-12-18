package tfe_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// lockTokenAuthenticator signs in the caller with a stored access token ID, so
// that a lock taken with that token is the lock of the caller.
type lockTokenAuthenticator struct{}

func (lockTokenAuthenticator) AuthenticateToken(_ context.Context, raw string) (identity.Principal, error) {
	if raw != "test-token" {
		return identity.Principal{}, identity.ErrUnauthenticated
	}

	var p identity.Principal

	p.Subject = "tester"
	p.DisplayName = "Tester"
	p.TokenID = "tok-1"

	return p, nil
}

// gateCapture answers the workspace with the lock of the caller, or with no
// lock, and keeps the Authority of the declare.
type gateCapture struct {
	stubWorkspaces

	locked bool
	auth   *workspace.Authority
}

func (g gateCapture) GetByID(ctx context.Context, id workspace.ID) (workspace.Workspace, error) {
	ws, err := g.stubWorkspaces.GetByID(ctx, id)
	if err != nil {
		return workspace.Workspace{}, err
	}

	if g.locked {
		ws.Lock.ID = "lock-1"
		ws.Lock.Holder = "tester"
		ws.Lock.TokenID = "tok-1"
	}

	return ws, nil
}

func (g gateCapture) BeginStateInCollection(
	_ context.Context, _ workspace.ID, _ string, _ workspace.NewState, auth workspace.Authority,
) (workspace.PendingState, error) {
	*g.auth = auth

	return workspace.PendingState{}, workspace.ErrNotLocked
}

// TestCreateStateVersionTellsTheDomainWhenGatesWereSkipped proves that a declare
// under the lock of the caller names that the unlocked-write gates did not run,
// so that the domain refuses the declare when the lock is gone at the write.
// A declare of a caller that does not hold the lock runs the gates and does not
// set the flag. Without the flag a force-unlock between the read of the lock and
// the write would turn the write into an unlocked write that no gate checked.
func TestCreateStateVersionTellsTheDomainWhenGatesWereSkipped(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		locked      bool
		wantSkipped bool
	}{
		{name: "the caller holds the lock", locked: true, wantSkipped: true},
		{name: "no one holds the lock", locked: false, wantSkipped: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var got workspace.Authority

			handler, err := tfe.NewHandler(tfe.Config{
				Registry:       nil,
				Authenticator:  lockTokenAuthenticator{},
				Authorizer:     allowAll(),
				AddressGate:    nil,
				Logger:         slog.New(slog.DiscardHandler),
				Namespaces:     newTestNamespaces(t),
				Workspaces:     gateCapture{stubWorkspaces: stubWorkspaces{}, locked: tc.locked, auth: &got},
				OutputChecker:  newTestOutputChecker(t, allowAll(), stubWorkspaces{}),
				BaseURL:        baseurl.Resolver{},
				Audit:          newTestAudit(),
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

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, createStateRequest(
				t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(4, stateCreateOutputs()),
			))

			if rec.Code != http.StatusConflict {
				t.Fatalf("status %d, want 409 from the stub refusal; body %s", rec.Code, rec.Body.String())
			}

			if got.GatesSkipped != tc.wantSkipped {
				t.Fatalf("GatesSkipped = %v, want %v", got.GatesSkipped, tc.wantSkipped)
			}
		})
	}
}
