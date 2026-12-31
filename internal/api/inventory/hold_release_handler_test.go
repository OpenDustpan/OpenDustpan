package inventory_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	apiinventory "opendustpan.org/opendustpan/internal/api/inventory"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const releaseBody = `{"jobs":["job-a"],"reason":"private explanation"}`

type releaseStub struct {
	calls int
	in    *changehold.Release
	err   error
}

func (s *releaseStub) Release(_ context.Context, in *changehold.Release) error {
	s.calls++
	s.in = in
	return s.err
}

type releaseCaller struct{ tokenAuthenticator }

func (a releaseCaller) AuthenticateToken(ctx context.Context, token string) (identity.Principal, error) {
	p, err := a.tokenAuthenticator.AuthenticateToken(ctx, token)
	if err != nil {
		return p, err
	}

	p.Kind, p.TokenID = identity.KindPerson, "key-1"
	return p, nil
}

type releasePolicy struct {
	identity.AdminOnly

	deny identity.Action
}

func (p releasePolicy) Authorize(
	_ context.Context,
	_ identity.Principal,
	a identity.Action,
	obj identity.Object,
) error {
	if a == p.deny {
		return identity.ErrDenied
	}
	if a == identity.ActionNamespaceRead && obj == identity.NamespaceObject("acme") {
		return nil
	}
	if (a == identity.ActionUnitRead || a == identity.ActionJobRead || a == identity.ActionUnitWriteForced) &&
		obj.UnitID() == "ws-1" &&
		obj.String() == "opentofu:acme/network" {
		return nil
	}

	return identity.ErrDenied
}

func holdHandler(
	t *testing.T,
	svc apiinventory.HoldReleaseService,
	units coreinventory.Reader,
	deny identity.Action,
	log *testAudit,
) http.HandlerFunc {
	t.Helper()
	return newReleaseHandler(t, units, deny, log).HoldReleaseHandler(svc)
}

type releaseNamespaceStore struct {
	homedNamespaceStore

	id namespace.ID
}

func (s releaseNamespaceStore) GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error) {
	ns, err := s.homedNamespaceStore.GetNamespace(ctx, name)
	ns.ID = s.id
	return ns, err
}

func newReleaseHandler(
	t *testing.T,
	units coreinventory.Reader,
	deny identity.Action,
	log *testAudit,
) *apiinventory.Handler {
	t.Helper()
	return newReleaseHandlerWithAuth(t, units, deny, log, holdAccess{
		auth: releaseCaller{tokenAuthenticator{}}, guard: stategate.Off("the test keeps no gates"), sessions: nil,
	})
}

type holdAccess struct {
	auth     identity.Authenticator
	guard    stategate.Guard
	sessions *sessionauth.Checker
}

func newReleaseHandlerWithAuth(
	t *testing.T, units coreinventory.Reader, deny identity.Action, log *testAudit,
	access holdAccess,
) *apiinventory.Handler {
	t.Helper()
	var cfg apiinventory.Config
	var err error
	cfg.Namespaces, err = namespace.NewService(
		namespace.Config{
			Store:        releaseNamespaceStore{homedNamespaceStore{}, namespace.NewID()},
			Now:          nil,
			Installation: "test-region",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Units = units
	cfg.Deleted = &memDeleted{entries: nil}
	cfg.Lifecycles = testLifecycles()
	cfg.ReadScope = fixedScope{err: nil, ids: nil, all: true}
	cfg.Authenticator = access.auth
	cfg.Sessions = access.sessions
	cfg.Authorizer = releasePolicy{identity.AdminOnly{}, deny}
	cfg.Logger = slog.New(slog.DiscardHandler)
	cfg.Audit = log
	cfg.StateGuard = access.guard
	h, err := apiinventory.NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}

	return h
}

func releaseUnit() coreinventory.Entry {
	var e coreinventory.Entry
	e.Namespace, e.Tool, e.Name, e.UnitID = "acme", workspace.InventoryTool, "network", "ws-1"

	return e
}

func callRelease(t *testing.T, serve http.HandlerFunc, name, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body))
	r.SetPathValue("namespace", name)
	r.SetPathValue("unit_id", id)
	r.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	serve(rec, r)

	return rec
}

func TestHoldReleaseHandler(t *testing.T) {
	t.Parallel()
	var svc releaseStub
	log := newTestAudit()
	serve := holdHandler(t, &svc, wrongIDReader{Reader: nil, row: releaseUnit()}, "", log)
	rec := callRelease(t, serve, "acme", "ws-1", releaseBody)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 || svc.calls != 1 || svc.in == nil ||
		len(log.entries) != 0 {
		t.Fatalf("release: %d %s, %d calls and %d entries", rec.Code, rec.Body.String(), svc.calls, len(log.entries))
	}
	checkReleaseInput(t, svc.in)
}

func checkReleaseInput(t *testing.T, in *changehold.Release) {
	t.Helper()
	if in.Unit.UnitID() != "ws-1" || in.Unit.Tool() != workspace.InventoryTool ||
		in.Fence.Namespace != "acme" || in.Fence.FailoverVersion != 1 ||
		in.Principal.Subject != "tester" ||
		in.Principal.TokenID != "key-1" ||
		!slices.Equal(in.Request.Jobs, []string{"job-a"}) ||
		in.Request.Reason != "private explanation" {
		t.Fatalf("wrong input: %+v", in)
	}
}

func TestHoldReleaseHandlerRefusesBeforeService(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		ns     string
		id     string
		deny   identity.Action
		status int
		code   string
	}{
		{"bad namespace", "bad/name", "ws-1", "", 404, errcode.LockTargetNotFound},
		{"wrong namespace", "other", "ws-1", "", 404, errcode.LockTargetNotFound},
		{"wrong row ID", "acme", "ws-other", "", 404, errcode.LockTargetNotFound},
		{"bad ID", "acme", "ws-bad/id", "", 404, errcode.LockTargetNotFound},
		{"namespace hidden", "acme", "ws-1", identity.ActionNamespaceRead, 404, errcode.LockTargetNotFound},
		{"unit hidden", "acme", "ws-1", identity.ActionUnitRead, 404, errcode.LockTargetNotFound},
		{"no forced write", "acme", "ws-1", identity.ActionUnitWriteForced, 403, errcode.AccessDenied},
		{"bad body", "acme", "ws-1", "", 400, errcode.RequestBodyInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var svc releaseStub
			log := newTestAudit()
			serve := holdHandler(t, &svc, wrongIDReader{Reader: nil, row: releaseUnit()}, tc.deny, log)
			rec := callRelease(t, serve, tc.ns, tc.id, `{"reason":"private"}`)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) || svc.calls != 0 {
				t.Fatalf("response %d %s and %d calls", rec.Code, rec.Body.String(), svc.calls)
			}
			if len(log.entries) != 1 || log.entries[0].Outcome != audit.OutcomeDenied ||
				strings.Contains(log.entries[0].Reason, "private") {
				t.Fatalf("denials: %v", log.entries)
			}
		})
	}
}

func TestHoldReleaseHandlerDoesNotRepeatServiceAudit(t *testing.T) {
	t.Parallel()
	var svc releaseStub
	svc.err = errors.Join(changehold.ErrChanged, errDriver)
	log := newTestAudit()
	serve := holdHandler(t, &svc, wrongIDReader{Reader: nil, row: releaseUnit()}, "", log)
	rec := callRelease(t, serve, "acme", "ws-1", releaseBody)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), errcode.ChangeHoldChanged) || svc.calls != 1 ||
		len(log.entries) != 0 {
		t.Fatalf(
			"service refusal: %d %s, %d calls and %d entries",
			rec.Code,
			rec.Body.String(),
			svc.calls,
			len(log.entries),
		)
	}
}

func TestHoldReleaseHandlerNeedsSignedInPOST(t *testing.T) {
	t.Parallel()
	var svc releaseStub
	serve := holdHandler(t, &svc, wrongIDReader{Reader: nil, row: releaseUnit()}, "", newTestAudit())
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(releaseBody))
	r.SetPathValue("namespace", "acme")
	r.SetPathValue("unit_id", "ws-1")
	rec := httptest.NewRecorder()
	serve(rec, r)
	if rec.Code != http.StatusUnauthorized || svc.calls != 0 {
		t.Fatalf("unsigned POST: %d and %d calls", rec.Code, svc.calls)
	}
}

func TestHoldReleaseHandlerMissingUnit(t *testing.T) {
	t.Parallel()
	var svc releaseStub
	log := newTestAudit()
	units := &memReader{entries: nil, err: coreinventory.ErrUnitNotFound}
	serve := holdHandler(t, &svc, units, "", log)
	rec := callRelease(t, serve, "acme", "ws-1", releaseBody)
	if rec.Code != http.StatusNotFound || svc.calls != 0 || len(log.entries) != 1 {
		t.Fatalf("missing unit: %d, %d calls and %d entries", rec.Code, svc.calls, len(log.entries))
	}
	if e := log.entries[0]; e.Object != "acme" || e.ObjectID != "" || e.Outcome != audit.OutcomeDenied {
		t.Fatalf("expected a refusal on the namespace only, got %+v", e)
	}
}
