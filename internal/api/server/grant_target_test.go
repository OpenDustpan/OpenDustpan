package server_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

var errGrantTargetRead = errors.New("grant-target-read-canary")

type grantTargetStore struct {
	access.Store

	failAt string
	reads  int
}

func (s *grantTargetStore) CreateGrant(ctx context.Context, g access.Grant, fence namespace.Fence,
	e audit.Entry, check access.GrantCheck,
) error {
	return s.Store.CreateGrant(ctx, g, fence, e, func(ctx context.Context, r access.GrantReads) error {
		rr, ok := r.(access.ReachReads)
		if !ok {
			return access.ErrInvalid
		}
		return check(ctx, grantTargetReads{ReachReads: rr, store: s})
	})
}

type grantTargetReads struct {
	access.ReachReads

	store *grantTargetStore
}

// Fail only the first target read in the write. Preflight and the retry use the store.
func (r grantTargetReads) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	if id == "prn-svc" && r.store.failAt == "principal" {
		r.store.reads++
		if r.store.reads == 1 {
			return principal.Principal{}, errGrantTargetRead
		}
	}
	return r.ReachReads.GetPrincipal(ctx, id)
}

func (r grantTargetReads) GrantTargetSubjects(ctx context.Context, subject string) ([]access.Subject, error) {
	if r.store.failAt == "subjects" {
		r.store.reads++
		if r.store.reads == 1 {
			return nil, errGrantTargetRead
		}
	}
	return r.ReachReads.GrantTargetSubjects(ctx, subject)
}

func TestGrantAdminDelegationTargetReadFailure(t *testing.T) {
	t.Parallel()
	for _, read := range []string{"principal", "subjects"} {
		t.Run(read, func(t *testing.T) {
			t.Parallel()
			checkTargetReadFailure(t, read)
		})
	}
}

func checkTargetReadFailure(t *testing.T, read string) {
	t.Helper()

	var parts accessFixtureParts
	parts.entries = func(st *sqlite.Store) auditStore { return st }
	parts.now = func() time.Time { return time.Date(2026, time.October, 14, 12, 0, 0, 0, time.UTC) }

	var store grantTargetStore
	store.failAt = read
	f := newAccessFixtureStore(t, parts, func(s access.Store) access.Store {
		store.Store = s
		return &store
	})
	// Only the bootstrap token has the administrator flag. Permit token writes for this fixture.
	f.handler.SetFreshPolicy(freshstep.PolicyFunc(func(context.Context) bool { return false }))
	f.seedService(t, "svc")
	if read == "subjects" {
		e := storetest.ServerChange(parts.now(), principal.Ref("prn-svc"))
		if err := f.store.DisablePrincipal(t.Context(), "prn-svc", e); err != nil {
			t.Fatal(err)
		}
	}

	const path = "/api/server/principals/prn-svc/grants"
	const body = `{"subject":"principal:prn-bob","role":"token-manager"}`
	if read == "subjects" {
		checkDeniedTargetLookup(t, f, &store, body)
	}
	before := len(grantServerEntries(t, f))
	rec := f.asToken(t, "admin", http.MethodPost, path, []byte(body))
	checkTargetFailureResponse(t, rec, store.reads)

	subject := access.Subject{Kind: access.SubjectPrincipal, ID: "prn-bob"}
	grants, err := f.store.GrantsOf(t.Context(), subject)
	if err != nil || len(grants) != 0 {
		t.Fatalf("grants after failure = %d, error = %v", len(grants), err)
	}
	checkTargetFailureAudit(t, f, before)

	rec = f.asToken(t, "admin", http.MethodPost, path, []byte(body))
	// The retry reads the row of the target for the check of its kind, and again
	// in the walk. It reads the subjects one time.
	want := map[string]int{"principal": 3, "subjects": 2}[read]
	if rec.Code != http.StatusCreated || store.reads != want {
		t.Fatalf("retry status = %d, target reads = %d", rec.Code, store.reads)
	}
	grants, err = f.store.GrantsOf(t.Context(), subject)
	if err != nil || len(grants) != 1 ||
		grants[0].Object != identity.PrincipalObject("prn-svc") || grants[0].Role != access.RoleTokenManager {
		t.Fatal("retry did not grant token-manager on the service principal")
	}
}

func checkTargetFailureAudit(t *testing.T, f accessFixture, before int) {
	t.Helper()
	entries := grantServerEntries(t, f)
	if len(entries) != before+1 {
		t.Fatalf("new audit entries = %d, want one", len(entries)-before)
	}
	e := entries[0]
	want := "grants " + identity.PrincipalObject("prn-svc").String() + " principal:prn-bob token-manager"
	if e.Namespace != audit.ServerScope || e.Subject != "admin" || e.Object != want ||
		e.Action != string(identity.ActionServerManageAccess) || e.Outcome != audit.OutcomeFailure {
		t.Error("want one failed server grant for admin on prn-svc")
	}
	if e.Reason != "" || e.ObjectID != "" || len(e.Changes) != 0 ||
		strings.Contains(fmt.Sprintf("%+v", e), errGrantTargetRead.Error()) {
		t.Error("failure audit contains a reason, success metadata or the read error")
	}
}

func checkTargetFailureResponse(t *testing.T, rec *httptest.ResponseRecorder, reads int) {
	t.Helper()
	const want = `{"message":"internal error","code":500,"errorCode":"server.internal"}` + "\n"
	if reads != 1 || rec.Code != http.StatusInternalServerError || rec.Body.String() != want ||
		rec.Header().Get("Location") != "" || strings.Contains(fmt.Sprint(rec.Header()), errGrantTargetRead.Error()) {
		t.Errorf("reads = %d, status = %d, body = %q", reads, rec.Code, rec.Body.String())
	}
}

// A caller without manage-access gets the same answer for a disabled
// target and an absent one. Neither request may start a target walk.
func checkDeniedTargetLookup(t *testing.T, f accessFixture, store *grantTargetStore, body string) {
	t.Helper()
	const want = `{"message":"forbidden: you need the action server:manage-access on this principal",` +
		`"code":403,"errorCode":"access.denied","errorArgs":{"action":"server:manage-access","objectKind":"principal"}}` + "\n"
	before := len(grantServerEntries(t, f))
	for _, id := range []string{"prn-svc", "prn-absent"} {
		rec := f.asToken(t, "bob", http.MethodPost, "/api/server/principals/"+id+"/grants", []byte(body))
		if rec.Code != http.StatusForbidden || rec.Body.String() != want || store.reads != 0 ||
			rec.Header().Get("Location") != "" {
			t.Fatalf("status %d, body %q, target reads %d", rec.Code, rec.Body.String(), store.reads)
		}
	}

	checkDeniedTargetAudit(t, f, before)
}

// The denial limiter records one denial for this caller and route.
func checkDeniedTargetAudit(t *testing.T, f accessFixture, before int) {
	t.Helper()
	entries := grantServerEntries(t, f)
	if len(entries) != before+1 {
		t.Fatalf("denial audit delta %d, want one", len(entries)-before)
	}
	e := entries[0]
	if e.Subject != "bob" || e.Namespace != audit.ServerScope || e.Outcome != audit.OutcomeDenied ||
		e.Action != string(identity.ActionServerManageAccess) || e.ObjectID != "" || len(e.Changes) != 0 ||
		e.Reason != "denied by policy on POST /api/server/principals/{principal}/grants" {
		t.Error("want one server policy denial without success metadata")
	}
}
