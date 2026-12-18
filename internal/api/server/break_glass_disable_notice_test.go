package server_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	denials "opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

type disableReads struct {
	*sqlite.Store
	reads int
}

func (s *disableReads) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	s.reads++
	return s.Store.GetPrincipal(ctx, id)
}

func disableClock() time.Time {
	return time.Date(2026, time.October, 14, 12, 0, 0, 0, time.UTC)
}

func disableHandler(t *testing.T, denied bool, second bool) (testHandler, *disableReads) {
	t.Helper()
	st := openServerTemplateStore(t, filepath.Join(t.TempDir(), "dustpan.db"))
	var f accessFixture
	f.store = st
	f.seed(t, "operator", access.RoleSiteAdministrator, identity.ServerObject())
	f.seedWorkingBreakGlass(t, "bg-a")
	if second {
		f.seedWorkingBreakGlass(t, "bg-b")
	}
	reads := &disableReads{Store: st, reads: 0}
	svc, err := principal.NewService(principal.Config{
		Store: reads, Guard: allowAllGuard{}, GroupReach: allowAllReach{}, Now: disableClock,
		TempAdmins: nil, Namespaces: nil, Tokens: nil, NewID: nil,
	})
	if err != nil {
		t.Fatal("create principal service")
	}
	h := principalHandlerWithPolicy(t, svc, st, reachConfigOf(svc), principalHandlerOptions{
		now: disableClock, authenticator: floorAuth{"operator-token": floorIdentity("operator", "Operator")},
		logger: nil, onAuditFailure: nil, tempAdmins: nil,
	}, selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionServerManagePrincipals: denied}})
	return h, reads
}

func TestBreakGlassDisableDeniedBeforeLookup(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"prn-bg-a", "prn-absent"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			h, s := disableHandler(t, true, true)
			before := len(serverEntries(t, s.Store))
			status, body := floorCall(t, h, http.MethodPost, floorPath(http.MethodPost, id), "operator-token")
			var got errorAnswer
			if status != http.StatusForbidden || json.Unmarshal([]byte(body), &got) != nil ||
				got != (errorAnswer{Code: 403, ErrorCode: errcode.AccessDenied, Message: "forbidden"}) {
				t.Fatalf("disable response = %d, want the plain 403 refusal", status)
			}
			if s.reads != 0 {
				t.Fatal("the denied request read the principal")
			}
			entries := serverEntries(t, s.Store)
			if len(entries) != before+1 || entries[0].Namespace != audit.ServerScope ||
				entries[0].Action != string(identity.ActionServerManagePrincipals) || entries[0].Outcome != audit.OutcomeDenied ||
				entries[0].Reason != denials.ReasonPolicy+" on POST /api/server/principals/{id}/disable" || len(entries[0].Changes) != 0 {
				t.Fatal("want one server policy denial without changes")
			}
			checkNoDisable(t, s.Store)
		})
	}
}

func checkNoDisable(t *testing.T, st *sqlite.Store) {
	t.Helper()
	p, err := st.GetPrincipal(t.Context(), "prn-bg-a")
	if err != nil || !p.DisabledAt.IsZero() {
		t.Fatal("want an enabled account")
	}
	scopes, err := st.Notifications().Scopes(t.Context(), "disable-test")
	if err != nil || len(scopes) != 0 {
		t.Fatal("want an empty outbox in every scope")
	}
}

func TestBreakGlassDisableNoticeFloor(t *testing.T) {
	t.Parallel()
	h, s := disableHandler(t, false, false)
	before := len(serverEntries(t, s.Store))
	status, body := floorCall(t, h, http.MethodPost, floorPath(http.MethodPost, "prn-bg-a"), "operator-token")
	var got errorAnswer
	if status != 409 || json.Unmarshal([]byte(body), &got) != nil || got.Code != 409 || got.ErrorCode != errcode.PrincipalNoWorkingBreakGlass {
		t.Fatalf("disable response = %d, want the floor refusal", status)
	}
	entries := serverEntries(t, s.Store)
	if len(entries) != before+1 || entries[0].Namespace != audit.ServerScope ||
		entries[0].Object != principal.Ref("prn-bg-a") ||
		entries[0].Action != string(identity.ActionServerManagePrincipals) || entries[0].Outcome != audit.OutcomeDenied ||
		entries[0].Reason != got.ErrorCode || len(entries[0].Changes) != 0 {
		t.Fatal("want one server floor denial without changes")
	}
	checkNoDisable(t, s.Store)
}

func TestBreakGlassDisableNoticeCommit(t *testing.T) {
	t.Parallel()
	h, s := disableHandler(t, false, true)
	before := len(serverEntries(t, s.Store))
	status, _ := floorCall(t, h, http.MethodPost, floorPath(http.MethodPost, "prn-bg-a"), "operator-token")
	p, err := s.Store.GetPrincipal(t.Context(), "prn-bg-a")
	if status != 200 || err != nil || !p.DisabledAt.Equal(disableClock()) || s.reads == 0 {
		t.Fatalf("disable response = %d, want 200 and a stored disable", status)
	}
	count, err := s.CountWorkingBreakGlass(t.Context(), disableClock())
	if err != nil || count != 1 {
		t.Fatal("want one working account after the disable")
	}
	entries := serverEntries(t, s.Store)
	if len(entries) != before+1 || entries[0].Namespace != audit.ServerScope ||
		entries[0].Object != principal.Ref("prn-bg-a") ||
		entries[0].Action != string(identity.ActionServerManagePrincipals) || entries[0].Outcome != audit.OutcomeSuccess {
		t.Fatal("want one server disable entry")
	}
	rows, err := s.Notifications().After(t.Context(), notify.ServerScope(), 0, 2)
	if err != nil {
		t.Fatal("read the server outbox")
	}
	if len(rows) != 1 {
		t.Fatalf("server notices = %d, want one", len(rows))
	}
	n := rows[0]
	key := "break-glass.disabled/prn-bg-a/" + strconv.FormatInt(disableClock().UnixMilli(), 10)
	attrs := map[string]string{
		"principal.id": "prn-bg-a", "actor.kind": "person", "actor.id": "prn-operator",
		"disabled.at": disableClock().Format(time.RFC3339), "working.remaining": "1",
	}
	if n.Type != "break-glass.disabled" || !n.Scope.IsServer() || n.Severity != notify.SeverityWarning ||
		n.DedupeKey != key || !n.At.Equal(disableClock()) || !maps.Equal(n.Attributes, attrs) ||
		n.Subject != "" || n.Agent != "" || len(n.Links) != 0 ||
		n.Summary != "Break-glass account prn-bg-a was disabled by person prn-operator." ||
		!slices.Equal(n.Recipients, []notify.Recipient{{Principal: "", Group: "", Admins: true}}) {
		t.Fatal("invalid disable notice or recipient")
	}
	for k, v := range map[string]string{"notice.type": string(n.Type), "notice.dedupe-key": key, "working.remaining": "1"} {
		if !slices.ContainsFunc(entries[0].Changes, func(c audit.Change) bool { return c.Key == k && c.New == v }) {
			t.Errorf("missing audit change %s", k)
		}
	}
}
