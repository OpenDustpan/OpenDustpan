package dustpan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// scopeFixture is a SQLite store with the namespaces acme and other, the
// stack acme/web/prod, and an access.Authorizer over it.
type scopeFixture struct {
	store *sqlite.Store
	authz *access.Authorizer
	unit  identity.Object
}

// scopeAt is the time of every seeded record.
func scopeAt() time.Time {
	return time.Date(2026, time.October, 14, 12, 0, 0, 0, time.UTC)
}

func newScopeFixture(t *testing.T) scopeFixture {
	t.Helper()

	st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	for _, ns := range []namespace.Name{"acme", "other"} {
		if _, createErr := namespaces.Create(t.Context(), ns); createErr != nil {
			t.Fatalf("create namespace %s: %v", ns, createErr)
		}
	}

	rec, err := st.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}

	ref := stack.Ref{Namespace: "acme", Project: "web", Stack: "prod"}
	s := stack.Stack{
		NamespaceID: "",
		CreatedAt:   scopeAt(), UpdatedAt: scopeAt(), Tags: map[string]string{}, Ref: ref, ID: "stk-scope", Version: 0,
	}

	if createErr := st.CreateStack(t.Context(), s, rec.Fence()); createErr != nil {
		t.Fatalf("create stack: %v", createErr)
	}

	unit, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: st, Callers: st, Collections: nil, Units: st, Principals: st,
	})
	if err != nil {
		t.Fatalf("authorizer: %v", err)
	}

	return scopeFixture{store: st, authz: authz, unit: unit.WithUnitID(string(s.ID))}
}

// seed stores the principal "prn-<subject>" with a viewer grant on obj.
func (f scopeFixture) seed(t *testing.T, subject string, obj identity.Object) {
	t.Helper()

	prn := principal.Principal{
		CreatedAt:   scopeAt(),
		UpdatedAt:   scopeAt(),
		DisabledAt:  time.Time{},
		ID:          "prn-" + subject,
		Subject:     subject,
		DisplayName: "",
		Kind:        principal.KindPerson,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}
	change := storetest.ServerChange(scopeAt(), "principal:"+prn.ID)
	if err := f.store.CreatePrincipal(t.Context(), prn, change); err != nil {
		t.Fatalf("seed principal: %v", err)
	}

	grt := access.Grant{
		ExpiresAt: nil,
		CreatedAt: scopeAt(), Condition: nil, Object: obj, ID: "grt-" + subject, Role: access.RoleViewer,
		CreatedBy: "admin", Subject: access.Subject{Kind: access.SubjectPrincipal, ID: prn.ID},
	}
	fence, e := storetest.GrantWrite(t, f.store, obj, scopeAt(), "grant:"+grt.ID)

	if err := f.store.CreateGrant(t.Context(), grt, fence, e, nil); err != nil {
		t.Fatalf("seed grant: %v", err)
	}
}

// TestDeletedReadScope proves the read scope of the deleted-units list: a
// grant on the namespace covers every unit of that namespace and none of
// another, a grant on a unit covers its stable ID in its own namespace only,
// and a caller with no grant reads nothing.
func TestDeletedReadScope(t *testing.T) {
	t.Parallel()

	f := newScopeFixture(t)
	f.seed(t, "nina", identity.NamespaceObject("acme"))
	f.seed(t, "uma", f.unit)

	cases := []struct {
		name    string
		subject string
		ns      namespace.Name
		wantIDs []string
		wantAll bool
	}{
		{name: "namespace grant", subject: "nina", ns: "acme", wantIDs: nil, wantAll: true},
		{name: "namespace grant elsewhere", subject: "nina", ns: "other", wantIDs: []string{}, wantAll: false},
		{name: "unit grant", subject: "uma", ns: "acme", wantIDs: []string{"stk-scope"}, wantAll: false},
		{name: "unit grant elsewhere", subject: "uma", ns: "other", wantIDs: []string{}, wantAll: false},
		{name: "no grant", subject: "nobody", ns: "acme", wantIDs: []string{}, wantAll: false},
	}

	scope := deletedReadScope{authz: f.authz, units: nil, deleted: nil}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := identity.Principal{
				TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
				Subject:        tc.subject,
				DisplayName:    "",
				Admin:          false,
				TokenID:        "",
				TokenExpiresAt: time.Time{},
				Kind:           "",
				Credential:     "",
				JobID:          "",
			}

			all, ids, err := scope.ReadableUnits(t.Context(), p, tc.ns)
			if err != nil {
				t.Fatalf("readable units: %v", err)
			}

			if all != tc.wantAll || (!all && !slices.Equal(ids, tc.wantIDs)) {
				t.Fatalf("readable units = %v %v, want %v %v", all, ids, tc.wantAll, tc.wantIDs)
			}
		})
	}
}

// TestDeletedReadScopeFailsClosed proves that the scope of AdminOnly gives
// every deleted unit to an administrator and none to anyone else.
func TestDeletedReadScopeFailsClosed(t *testing.T) {
	t.Parallel()

	scope := deletedReadScope{authz: identity.AdminOnly{}, units: nil, deleted: nil}

	for _, admin := range []bool{true, false} {
		p := identity.Principal{
			TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
			Subject:        "someone",
			DisplayName:    "",
			Admin:          admin,
			TokenID:        "",
			TokenExpiresAt: time.Time{},
			Kind:           "",
			Credential:     "",
			JobID:          "",
		}

		all, ids, err := scope.ReadableUnits(t.Context(), p, "acme")
		if err != nil || all != admin || len(ids) != 0 {
			t.Fatalf("admin %v: readable units = %v %v %v, want %v and no ID", admin, all, ids, err, admin)
		}
	}
}

// leftOutScope is an Authorizer whose scope is fixed. It allows nothing: the
// deleted read scope reads the list only.
type leftOutScope struct{ scope identity.Scope }

func (leftOutScope) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return identity.ErrDenied
}

func (l leftOutScope) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return l.scope, nil
}

// TestDeletedReadScopeLeavesOut sends a scope that covers every object and
// leaves out namespaces directly to the deleted read scope, as the IP
// allowlist gate gives it to an administrator outside the list of a
// namespace: the left-out namespace gives no deleted unit, and another
// namespace gives each one.
func TestDeletedReadScopeLeavesOut(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	withUnit := identity.Every("acme")
	withUnit.Units = []identity.Object{unit.WithUnitID("stk-acme")}
	withUnit.Collections = []identity.Object{identity.CollectionObject("acme", "web")}

	cases := []struct {
		name    string
		scope   identity.Scope
		ns      namespace.Name
		wantAll bool
	}{
		{name: "the left-out namespace", scope: identity.Every("acme"), ns: "acme", wantAll: false},
		{name: "one of two left-out namespaces", scope: identity.Every("acme", "beta"), ns: "beta", wantAll: false},
		{name: "a namespace that shares a prefix", scope: identity.Every("acme"), ns: "acme-dev", wantAll: true},
		{name: "another namespace", scope: identity.Every("acme"), ns: "beta", wantAll: true},
		{name: "a unit of the left-out namespace in the sets", scope: withUnit, ns: "acme", wantAll: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			scope := deletedReadScope{authz: leftOutScope{scope: tc.scope}, units: nil, deleted: nil}
			p := identity.Principal{
				TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Subject: "ops-admin", DisplayName: "",
				Admin: true, TokenID: "", TokenExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
			}

			all, ids, err := scope.ReadableUnits(t.Context(), p, tc.ns)
			if err != nil {
				t.Fatalf("readable units: %v", err)
			}

			if all != tc.wantAll || (!all && len(ids) != 0) {
				t.Fatalf("readable units = %v %v, want all %v", all, ids, tc.wantAll)
			}
		})
	}
}

// TestBlobPurgerOutlivesTheRequest proves that the blob deletes of a purge
// run on a context that the request cannot cancel, with a deadline, and that
// a failed delete does not fail the purge: the record stays for the sweep.
func TestBlobPurgerOutlivesTheRequest(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	purger := blobPurger{logger: slog.New(slog.DiscardHandler)}

	var got error

	purger.deleteBlobs(ctx, "pulumi", "stk-1", func(c context.Context) error {
		if c.Err() != nil {
			got = fmt.Errorf("blob context: %w", c.Err())

			return got
		}

		if _, ok := c.Deadline(); !ok {
			got = errNoDeadline

			return got
		}

		return errors.New("object store unavailable") //nolint:err113 // A failure the purger only logs.
	})

	if got != nil {
		t.Fatal(got)
	}
}

// errNoDeadline reports a blob context without a deadline.
var errNoDeadline = errors.New("blob context has no deadline")

// TestBlobPurgerLogsAWaitAsInfo proves that a delete of the blobs of a purged
// unit that waits for a running backup or restore logs one INFO line that
// names the tool, the unit and the work, and no warning: the record stays for
// the sweep.
func TestBlobPurgerLogsAWaitAsInfo(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	purger := blobPurger{logger: slog.New(slog.NewTextHandler(&logs, nil))}
	work := blobguard.Work{Kind: blobguard.Backup, ID: "bkp-1"}

	purger.deleteBlobs(t.Context(), "pulumi", "stk-1", func(context.Context) error {
		return fmt.Errorf("delete blobs: %w", &blobguard.WaitError{Work: work})
	})

	got := logs.String()
	for _, want := range []string{"level=INFO", "tool=pulumi", "unit_id=stk-1", "running=\"backup bkp-1\""} {
		if !strings.Contains(got, want) {
			t.Fatalf("log = %q, want it to contain %q", got, want)
		}
	}

	if strings.Contains(got, "level=WARN") {
		t.Fatalf("log = %q, want no warning for a wait", got)
	}
}
