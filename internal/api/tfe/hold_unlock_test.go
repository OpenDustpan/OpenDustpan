package tfe_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type holdNamespaces struct {
	stubNamespaceStore

	owner namespace.ID
}

func (s holdNamespaces) GetNamespace(ctx context.Context, n namespace.Name) (namespace.Namespace, error) {
	ns, err := s.stubNamespaceStore.GetNamespace(ctx, n)
	ns.ID = s.owner
	return ns, err
}

type heldUnlockWorkspace struct {
	recordingForceUnlock

	owner namespace.ID
}

func (s heldUnlockWorkspace) GetByID(ctx context.Context, id workspace.ID) (workspace.Workspace, error) {
	ws, err := s.recordingForceUnlock.GetByID(ctx, id)
	ws.NamespaceID = s.owner
	return ws, err
}

type unlockSetup struct {
	who      identity.Principal
	denied   identity.Action
	gateErr  error
	mismatch bool
}

func (s unlockSetup) handler(t *testing.T, ws heldUnlockWorkspace, g *fakeGuard, entries *testAudit) *tfe.Handler {
	t.Helper()
	owner := ws.owner
	if s.mismatch {
		owner = namespace.NewID()
	}
	ns, err := namespace.NewService(
		namespace.Config{Store: holdNamespaces{stubNamespaceStore{}, owner}, Now: nil, Installation: "test-region"},
	)
	if err != nil {
		t.Fatal(err)
	}
	h, err := tfe.NewHandler(tfe.Config{
		Registry:      nil,
		Authenticator: principalAuthenticator{"test-token": s.who},
		Authorizer:    selectiveAuthorizer{deny: map[identity.Action]bool{s.denied: true}},
		AddressGate:   nil,
		Logger: slog.New(
			slog.DiscardHandler,
		),
		Namespaces:     ns,
		Workspaces:     ws,
		OutputChecker:  nil,
		BaseURL:        baseurl.Resolver{},
		Audit:          entries,
		OnAuditFailure: nil,
		DenialLimiter:  nil,
		Gate:           nil,
		MaxStateBytes:  0,
		Sessions:       nil,
		SessionPolicy:  nil,
		StateGuard:     g,
		Placer:         testPlacer(),
		Pools:          nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

const unlockJobs = `{"data":{"attributes":{"jobs":["job-a","job-b"],"reason":"operator checked"}}}`

func TestForceReleaseHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal error
		status  int
		code    string
	}{
		{"released", nil, 200, ""},
		{"none", changehold.ErrNone, 409, "change-hold.none"},
		{"changed", changehold.ErrChanged, 409, "change-hold.changed"},
		{"live", changehold.ErrJobRuns, 409, "change-hold.job-runs"},
		{"pending", changehold.ErrOpeningPending, 409, "change-hold.changed"},
		{"claim", &changehold.ClaimInUseError{Principal: "other", Job: "job-other", Claim: "private-claim"}, 409, "change-hold.in-use"},
		{"lock", &changehold.LockInUseError{Principal: "other", Job: "job-other"}, 409, "change-hold.in-use"},
		{"revision", fmt.Errorf("private-claim: %w", workspace.ErrConcurrentModification), 409, "workspace.changed-concurrently"},
		{"encrypted", workspace.ErrClientEncrypted, 409, "workspace.client-encrypted"},
		{"uncertain", fmt.Errorf("private-claim: %w", errGuardDown), 500, "server.internal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ws := heldUnlockWorkspace{newRecordingForceUnlock(nil), namespace.NewID()}
			guard := newFakeGuard(nil)
			var cfg unlockSetup
			cfg.who = kindedPrincipal(identity.KindPerson, identity.CredentialAccessToken, "")
			h := cfg.handler(t, ws, guard, newTestAudit())
			calls := 0
			h.UseTestRelease(func(_ context.Context, in *changehold.Release) error {
				calls++
				checkForcedRelease(t, in, guard)
				return tc.refusal
			})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, workspaceRequest(t, http.MethodPost, forceUnlockTarget, unlockJobs))
			if rec.Code != tc.status || calls != 1 || len(ws.recorded()) != 0 ||
				strings.Contains(rec.Body.String(), "private-claim") {
				t.Fatalf("status %d releases %d ordinary %d: %s", rec.Code, calls, len(ws.recorded()), rec.Body)
			}
			if tc.code != "" && decodeErrors(t, rec).Errors[0].Code != tc.code {
				t.Fatal(rec.Body)
			}
		})
	}
}

func checkForcedRelease(t *testing.T, in *changehold.Release, g *fakeGuard) {
	t.Helper()
	if len(g.seen) != 1 || g.seen[0].Action != identity.ActionUnitWriteForced ||
		g.seen[0].Operation != gate.OperationUnlock ||
		g.seen[0].Unit != in.Unit {
		t.Fatal("missing forced unlock admission")
	}
	if in.Principal.Subject != "tester" || in.Unit.UnitID() != "ws-test123" || in.Fence.Namespace != "acme" ||
		in.Fence.FailoverVersion != 1 ||
		in.By.Channel != audit.ChannelAPI {
		t.Fatal("wrong actor, unit or fence")
	}
	if !slices.Equal(in.Request.Jobs, []string{"job-a", "job-b"}) || in.Request.Reason != "operator checked" {
		t.Fatal("lost job preconditions")
	}
}

func TestForcedReleasePreconditions(t *testing.T) {
	t.Parallel()
	person := kindedPrincipal(identity.KindPerson, identity.CredentialAccessToken, "")
	job := kindedPrincipal(identity.KindPerson, identity.CredentialJobToken, "job-a")
	trust := kindedPrincipal(identity.KindPerson, identity.CredentialTrustToken, "")
	for _, tc := range []struct {
		name          string
		cfg           unlockSetup
		header, query string
		status        int
	}{
		{"hidden namespace", unlockSetup{person, identity.ActionNamespaceRead, nil, false}, "", "", 404},
		{"hidden unit", unlockSetup{person, identity.ActionUnitRead, nil, false}, "", "", 404},
		{"no forced write", unlockSetup{person, identity.ActionUnitWriteForced, nil, false}, "", "", 403},
		{"recreated", unlockSetup{person, "", nil, true}, "", "", 404},
		{"gate refusal", unlockSetup{person, "", errGuardDown, false}, "", "", 403},
		{"agent", unlockSetup{person, "", nil, false}, "api, mcp", "", 403},
		{"job", unlockSetup{job, "", nil, false}, "", "", 403},
		{"trust", unlockSetup{trust, "", nil, false}, "", "", 403},
		{"selector", unlockSetup{person, "", nil, false}, "", "?lock-id=x", 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ws := heldUnlockWorkspace{newRecordingForceUnlock(nil), namespace.NewID()}
			entries := newTestAudit()
			g := newFakeGuard(tc.cfg.gateErr)
			h := tc.cfg.handler(t, ws, g, entries)
			h.UseTestRelease(
				func(_ context.Context, _ *changehold.Release) error { t.Error("unexpected release"); return nil },
			)
			rec := httptest.NewRecorder()
			req := workspaceRequest(t, http.MethodPost, forceUnlockTarget+tc.query, unlockJobs)
			req.Header.Set("Dustpan-Channel", tc.header)
			h.ServeHTTP(rec, req)
			if rec.Code != tc.status || len(ws.recorded()) != 0 ||
				strings.Contains(rec.Body.String(), "operator checked") {
				t.Fatalf("status %d ordinary unlocks %d: %s", rec.Code, len(ws.recorded()), rec.Body)
			}
			if tc.cfg.gateErr == nil && len(g.seen) != 0 {
				t.Fatal("gate ran before preconditions")
			}
			if len(entries.entries) == 0 || entries.entries[0].Outcome != audit.OutcomeDenied {
				t.Fatal("missing denial")
			}
		})
	}
}
