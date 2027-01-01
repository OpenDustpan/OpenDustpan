package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// deleteFails is the store of the delete handler tests. failure is the
// answer of each delete with notice; nil sends it to the store.
type deleteFails struct {
	*sqlite.Store

	failure error
}

func (s *deleteFails) DeleteBreakGlassWithNotice(
	ctx context.Context, id string, e audit.Entry, n notify.Notification,
) error {
	if s.failure != nil {
		return s.failure
	}

	return s.Store.DeleteBreakGlassWithNotice(ctx, id, e, n)
}

// deleteHandler is disableHandler for the delete route, with a logger that
// writes to the returned buffer.
func deleteHandler(t *testing.T) (testHandler, *deleteFails, *bytes.Buffer) {
	t.Helper()

	st := openServerTemplateStore(t, filepath.Join(t.TempDir(), "dustpan.db"))

	var f accessFixture
	f.store = st
	f.seed(t, "operator", access.RoleSiteAdministrator, identity.ServerObject())
	f.seed(t, "plain", "", identity.ServerObject())
	f.seedWorkingBreakGlass(t, "bg-a")
	f.seedWorkingBreakGlass(t, "bg-b")

	store := &deleteFails{Store: st, failure: nil}

	svc, err := principal.NewService(principal.Config{
		Store: store, Guard: allowAllGuard{}, GroupReach: allowAllReach{}, Now: disableClock,
		TempAdmins: nil, Namespaces: nil, Tokens: nil, NewID: nil,
	})
	if err != nil {
		t.Fatal("create principal service")
	}

	var logs bytes.Buffer

	opts := principalHandlerOptions{
		now: disableClock, authenticator: floorAuth{"operator-token": floorIdentity("operator", "Operator")},
		logger: slog.New(slog.NewTextHandler(&logs, nil)), onAuditFailure: nil, tempAdmins: nil,
	}
	h := opts.withPolicy(t, svc, st, reachConfigOf(svc), selectiveAuthorizer{deny: map[identity.Action]bool{}})

	return h, store, &logs
}

func TestBreakGlassDeleteNoticeCommit(t *testing.T) {
	t.Parallel()

	h, s, _ := deleteHandler(t)
	before := len(serverEntries(t, s.Store))

	status, _ := floorCall(t, h, http.MethodDelete, floorPath(http.MethodDelete, "prn-bg-a"), "operator-token")

	_, err := s.GetPrincipal(t.Context(), "prn-bg-a")
	if status != http.StatusNoContent || !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("delete response = %d, %v; want 204 and a stored delete", status, err)
	}

	entries := serverEntries(t, s.Store)
	if len(entries) != before+1 || entries[0].Object != principal.Ref("prn-bg-a") ||
		entries[0].Outcome != audit.OutcomeSuccess {
		t.Fatal("want one delete entry")
	}

	checkDeleteNoticePayload(t, s, entries[0])
}

// checkDeleteNoticePayload checks the one notice of the delete of prn-bg-a and
// the changes of its entry e.
func checkDeleteNoticePayload(t *testing.T, s *deleteFails, e audit.Entry) {
	t.Helper()

	rows, err := s.Notifications().After(t.Context(), notify.ServerScope(), 0, 2)
	if err != nil || len(rows) != 1 {
		t.Fatalf("server notices = %d, %v; want one", len(rows), err)
	}

	n := rows[0]
	key := "break-glass.deleted/prn-bg-a/" + strconv.FormatInt(disableClock().UnixMilli(), 10)

	if n.Type != notify.BreakGlassDeleted || n.DedupeKey != key ||
		n.Attributes["deleted.at"] != disableClock().Format(time.RFC3339) ||
		n.Attributes["working.remaining"] != "1" || n.Attributes["actor.id"] != "prn-operator" ||
		n.Summary != "Break-glass account prn-bg-a was deleted by person prn-operator." {
		t.Fatalf("delete notice = %+v", n)
	}

	checkNoticeChanges(t, e, n, key)
}

func TestBreakGlassDeletePersonStoresNoNotice(t *testing.T) {
	t.Parallel()

	h, s, _ := deleteHandler(t)

	status, _ := floorCall(t, h, http.MethodDelete, floorPath(http.MethodDelete, "prn-plain"), "operator-token")
	if status != http.StatusNoContent {
		t.Fatalf("delete response = %d, want 204", status)
	}

	scopes, err := s.Notifications().Scopes(t.Context(), "delete-test")
	if err != nil || len(scopes) != 0 {
		t.Fatal("want an empty outbox in every scope")
	}
}

// TestBreakGlassDeleteFailure sends each refusal of the store to the delete
// route. The answer has the code of the refusal, the failure entry has the
// same reason, and one Warn line names the account and the cause.
func TestBreakGlassDeleteFailure(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		failure error
		code    string
		status  int
	}{
		{
			errors.Join(principal.ErrBreakGlassNoticeFailed, notify.ErrInvalid),
			errcode.PrincipalBreakGlassNoticeFailed, http.StatusInternalServerError,
		},
		{principal.ErrBreakGlassNoticeUnavailable, errcode.PrincipalBreakGlassNoticeUnavailable, http.StatusInternalServerError},
		{principal.ErrBreakGlassActorRefused, errcode.PrincipalBreakGlassNoticeRefused, http.StatusInternalServerError},
		{principal.ErrBreakGlassNeedsNotice, errcode.PrincipalBreakGlassNoticeRefused, http.StatusInternalServerError},
		{principal.ErrNotBreakGlass, errcode.PrincipalBreakGlassNoticeRefused, http.StatusInternalServerError},
		{maintenance.ErrInMaintenance, errcode.MaintenanceInMaintenance, http.StatusServiceUnavailable},
		{namespace.ErrFenced, errcode.NamespaceFenced, http.StatusConflict},
	} {
		t.Run(tc.code+"/"+tc.failure.Error(), func(t *testing.T) {
			t.Parallel()

			h, s, logs := deleteHandler(t)
			s.failure = tc.failure
			before := len(serverEntries(t, s.Store))

			status, body := floorCall(
				t,
				h,
				http.MethodDelete,
				floorPath(http.MethodDelete, "prn-bg-a"),
				"operator-token",
			)

			var got errorAnswer
			if status != tc.status || json.Unmarshal([]byte(body), &got) != nil || got.ErrorCode != tc.code {
				t.Fatalf("delete response = %d %s, want %d with %s", status, body, tc.status, tc.code)
			}

			if _, err := s.GetPrincipal(t.Context(), "prn-bg-a"); err != nil {
				t.Fatalf("account after the refused delete: %v", err)
			}

			checkDeleteFailureEntry(t, s.Store, before, tc.code)
			checkDeleteWarn(t, logs, "prn-bg-a")
		})
	}
}

// TestBreakGlassDeleteInMaintenance is a pinning row: in maintenance mode,
// the store refuses the delete of a break-glass account. The answer is 503,
// nothing is stored, and the failure entry has the reason of maintenance
// mode.
func TestBreakGlassDeleteInMaintenance(t *testing.T) {
	t.Parallel()

	h, s, logs := deleteHandler(t)
	if err := s.SetStateIf(t.Context(), maintenance.StateNormal, maintenance.StateMaintenance); err != nil {
		t.Fatal(err)
	}

	before := len(serverEntries(t, s.Store))

	status, body := floorCall(t, h, http.MethodDelete, floorPath(http.MethodDelete, "prn-bg-a"), "operator-token")

	var got errorAnswer
	if status != http.StatusServiceUnavailable || json.Unmarshal([]byte(body), &got) != nil ||
		got.ErrorCode != errcode.MaintenanceInMaintenance {
		t.Fatalf("delete response = %d %s, want 503 with %s", status, body, errcode.MaintenanceInMaintenance)
	}

	checkDeleteFailureEntry(t, s.Store, before, errcode.MaintenanceInMaintenance)
	checkDeleteWarn(t, logs, "prn-bg-a")

	scopes, err := s.Notifications().Scopes(t.Context(), "delete-test")
	if err != nil || len(scopes) != 0 {
		t.Fatal("want an empty outbox in every scope")
	}
}

func checkDeleteFailureEntry(t *testing.T, st *sqlite.Store, before int, code string) {
	t.Helper()

	entries := serverEntries(t, st)
	if len(entries) != before+1 {
		t.Fatalf("audit entries = %d, want %d", len(entries), before+1)
	}

	e := entries[0]
	if e.Object != principal.Ref("prn-bg-a") || e.Action != string(identity.ActionServerManagePrincipals) ||
		e.Outcome != audit.OutcomeFailure || e.Reason != code || len(e.Changes) != 0 {
		t.Fatalf("failure entry = %+v, want the reason %s", e, code)
	}
}

func checkDeleteWarn(t *testing.T, logs *bytes.Buffer, id string) {
	t.Helper()

	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	found := 0

	for _, line := range lines {
		if strings.Contains(line, "break-glass delete refused") {
			found++

			if !strings.Contains(line, "account="+id) || !strings.Contains(line, "cause=") ||
				!strings.Contains(line, "level=WARN") {
				t.Fatalf("Warn line = %q, want the account and the cause", line)
			}
		}
	}

	if found != 1 {
		t.Fatalf("Warn lines of the refused delete = %d, want one (%q)", found, logs.String())
	}
}

// nsDeleteFixture is the access fixture with two break-glass accounts of the
// namespace acme and one of the namespace beta.
func nsDeleteFixture(t *testing.T, reach bool) accessFixture {
	t.Helper()

	f := newAccessFixturePorts(t, accessPorts{
		collections: nil, settings: nil, authzSettings: access.FixedSettings(reach),
	})

	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)

	beta := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: at, Name: "beta", PrimaryInstallation: "",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	}
	if err := f.store.CreateNamespace(t.Context(), beta); err != nil {
		t.Fatal(err)
	}

	for _, a := range []struct {
		id string
		ns namespace.Name
	}{{"prn-ns-a", "acme"}, {"prn-ns-b", "acme"}, {"prn-ns-c", "beta"}} {
		p := principal.Principal{
			CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: a.id, Subject: a.id,
			DisplayName: "", Kind: principal.KindPerson, Source: principal.SourceLocal,
			Namespace: a.ns, GroupCount: 0, BreakGlass: true,
		}
		fence, e := storetest.GrantWrite(t, f.store, identity.NamespaceObject(a.ns), at, principal.Ref(a.id))

		if err := f.store.CreateNamespacePrincipal(t.Context(), p, fence, e); err != nil {
			t.Fatalf("create %s: %v", a.id, err)
		}
	}

	return f
}

func nsDeleteNotices(t *testing.T, f accessFixture) int {
	t.Helper()

	rows, err := f.store.Notifications().After(t.Context(), notify.ServerScope(), 0, 10)
	if err != nil {
		t.Fatal(err)
	}

	n := 0

	for i := range rows {
		if rows[i].Type == notify.BreakGlassDeleted {
			n++
		}
	}

	return n
}

func TestNamespaceBreakGlassDeleteNotice(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		caller  string
		reach   bool
		path    string
		want    int
		notices int
	}{
		{"bootstrap administrator", "admin", true, "/api/server/namespaces/acme/principals/prn-ns-a", http.StatusNoContent, 1},
		{
			"bootstrap administrator without installation reach", "admin", false,
			"/api/server/namespaces/acme/principals/prn-ns-a", http.StatusNoContent, 1,
		},
		{"account of another namespace", "admin", true, "/api/server/namespaces/acme/principals/prn-ns-c", http.StatusNotFound, 0},
		{
			"administrator of another authenticator", "embedder", true,
			"/api/server/namespaces/acme/principals/prn-ns-a", http.StatusInternalServerError, 0,
		},
		{
			// The authenticator of the fixture gives no principal kind, so a
			// caller that is not the bootstrap token is refused as an actor.
			"caller with no kind", "alice", true, "/api/server/namespaces/acme/principals/prn-ns-a",
			http.StatusInternalServerError, 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runNamespaceDelete(t, namespaceDelete{
				caller: tc.caller, path: tc.path, reach: tc.reach, want: tc.want, notices: tc.notices,
			})
		})
	}
}

func TestNamespaceBreakGlassDeleteInMaintenance(t *testing.T) {
	t.Parallel()

	f := nsDeleteFixture(t, true)
	if err := f.store.SetStateIf(t.Context(), maintenance.StateNormal, maintenance.StateMaintenance); err != nil {
		t.Fatal(err)
	}

	before := nsAuditTotal(t, f.store)

	f.as(t, "admin", apiCall{
		http.MethodDelete, "/api/server/namespaces/acme/principals/prn-ns-a", "", http.StatusServiceUnavailable,
	}, nil)

	entries := nsAuditEntries(t, f.store)
	if len(entries) != before+1 || entries[0].Outcome != audit.OutcomeFailure ||
		entries[0].Reason != errcode.MaintenanceInMaintenance {
		t.Fatalf("failure entry of acme = %+v, want the reason %s", entries[0], errcode.MaintenanceInMaintenance)
	}

	if nsDeleteNotices(t, f) != 0 {
		t.Fatal("a refused delete stored a notice")
	}

	if _, err := f.store.GetPrincipal(t.Context(), "prn-ns-a"); err != nil {
		t.Fatalf("account after the refused delete: %v", err)
	}
}

// namespaceDelete is one delete on the namespace route: the caller, the
// path, the reach setting, the status and the count of delete notices.
type namespaceDelete struct {
	caller  string
	path    string
	reach   bool
	want    int
	notices int
}

// runNamespaceDelete sends one delete on the namespace route as caller and
// checks the count of delete notices and the newest entry of acme.
func runNamespaceDelete(t *testing.T, d namespaceDelete) {
	t.Helper()

	caller, path, reach, want, notices := d.caller, d.path, d.reach, d.want, d.notices

	f := nsDeleteFixture(t, reach)
	before := nsAuditTotal(t, f.store)

	f.as(t, caller, apiCall{http.MethodDelete, path, "", want}, nil)

	if got := nsDeleteNotices(t, f); got != notices {
		t.Fatalf("delete notices = %d, want %d", got, notices)
	}

	entries := nsAuditEntries(t, f.store)
	if len(entries) != before+1 {
		t.Fatalf("audit entries of acme = %d, want %d", len(entries), before+1)
	}

	wantOutcome := audit.OutcomeSuccess
	if notices == 0 {
		wantOutcome = audit.OutcomeFailure
	}

	if entries[0].Outcome != wantOutcome {
		t.Fatalf("newest entry of acme = %+v, want %s", entries[0], wantOutcome)
	}

	if _, err := f.store.GetPrincipal(t.Context(), "prn-ns-c"); err != nil {
		t.Fatalf("account of beta: %v", err)
	}
}

func nsAuditEntries(t *testing.T, st *sqlite.Store) []audit.Entry {
	t.Helper()

	listing, err := st.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatal(err)
	}

	return listing.Entries
}

func nsAuditTotal(t *testing.T, st *sqlite.Store) int {
	t.Helper()

	return len(nsAuditEntries(t, st))
}
