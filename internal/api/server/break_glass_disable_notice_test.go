package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	denials "opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

type disableReads struct {
	*sqlite.Store

	log         bytes.Buffer
	reads       int
	failure     error
	invalidKind bool
	readErr     error
}

func (s *disableReads) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	s.reads++
	if s.readErr != nil {
		return principal.Principal{}, s.readErr
	}
	p, err := s.Store.GetPrincipal(ctx, id)
	if s.invalidKind {
		p.Kind = "robot"
	}
	return p, err
}

func disableClock() time.Time {
	return time.Date(2026, time.October, 14, 12, 0, 0, 0, time.UTC)
}

func disableHandler(t *testing.T, denied bool, accounts int) (testHandler, *disableReads) {
	t.Helper()
	return disableHandlerLogged(t, denied, accounts, nil)
}

// disableHandlerLogged is disableHandler with the logger of the handler.
func disableHandlerLogged(t *testing.T, denied bool, accounts int, logger *slog.Logger) (testHandler, *disableReads) {
	t.Helper()
	st := openServerTemplateStore(t, filepath.Join(t.TempDir(), "dustpan.db"))
	var f accessFixture
	f.store = st
	f.seed(t, "operator", access.RoleSiteAdministrator, identity.ServerObject())
	f.seedWorkingBreakGlass(t, "bg-a")
	if accounts == 2 {
		f.seedWorkingBreakGlass(t, "bg-b")
	}
	reads := &disableReads{log: bytes.Buffer{}, Store: st, reads: 0, failure: nil, invalidKind: false, readErr: nil}
	svc, err := principal.NewService(principal.Config{
		Store: reads, Guard: allowAllGuard{}, GroupReach: allowAllReach{}, Now: disableClock,
		TempAdmins: nil, Namespaces: nil, Tokens: nil, NewID: nil,
	})
	if err != nil {
		t.Fatal("create principal service")
	}
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(&reads.log, nil))
	}
	opts := principalHandlerOptions{
		now: disableClock, authenticator: floorAuth{"operator-token": floorIdentity("operator", "Operator")},
		logger: logger, onAuditFailure: nil, tempAdmins: nil,
	}
	h := opts.withPolicy(
		t,
		svc,
		st,
		reachConfigOf(svc),
		selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionServerManagePrincipals: denied}},
	)
	return h, reads
}

func TestBreakGlassDisableDeniedBeforeLookup(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"prn-bg-a", "prn-absent"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			h, s := disableHandler(t, true, 2)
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
				entries[0].Action != string(
					identity.ActionServerManagePrincipals,
				) || entries[0].Outcome != audit.OutcomeDenied ||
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
	h, s := disableHandler(t, false, 1)
	before := len(serverEntries(t, s.Store))
	status, body := floorCall(t, h, http.MethodPost, floorPath(http.MethodPost, "prn-bg-a"), "operator-token")
	var got errorAnswer
	want := errorAnswer{
		Code: 409, ErrorCode: errcode.PrincipalNoWorkingBreakGlass,
		Message: "The change leaves too few working break-glass accounts. " +
			"Add or enable a working break-glass account, then try again. See the break-glass accounts guide.",
	}
	if status != 409 || json.Unmarshal([]byte(body), &got) != nil || got != want {
		t.Fatalf("disable response = %d, want the floor refusal", status)
	}
	entries := serverEntries(t, s.Store)
	if len(entries) != before+1 || entries[0].Namespace != audit.ServerScope ||
		entries[0].Object != principal.Ref("prn-bg-a") ||
		entries[0].Action != string(
			identity.ActionServerManagePrincipals,
		) || entries[0].Outcome != audit.OutcomeDenied ||
		entries[0].Reason != got.ErrorCode || len(entries[0].Changes) != 0 {
		t.Fatal("want one server floor denial without changes")
	}
	checkNoDisable(t, s.Store)
}

func TestBreakGlassDisableNoticeCommit(t *testing.T) {
	t.Parallel()
	h, s := disableHandler(t, false, 2)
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
		entries[0].Action != string(
			identity.ActionServerManagePrincipals,
		) || entries[0].Outcome != audit.OutcomeSuccess {
		t.Fatal("want one server disable entry")
	}
	checkDisablePayload(t, s, entries[0])
}

func checkDisablePayload(t *testing.T, s *disableReads, e audit.Entry) {
	t.Helper()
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
		n.DedupeKey != key || !n.At.Equal(disableClock()) || !maps.Equal(n.Attributes, attrs) {
		t.Fatal("incorrect disable notice")
	}
	checkNoticeRecipients(t, n)
	checkNoticeChanges(t, e, n, key)
}

func checkNoticeRecipients(t *testing.T, n notify.Notification) {
	t.Helper()
	if n.Subject != "" || n.Agent != "" || len(n.Links) != 0 ||
		n.Summary != "Break-glass account prn-bg-a was disabled by person prn-operator." ||
		!slices.Equal(n.Recipients, []notify.Recipient{{Principal: "", Group: "", Admins: true}}) {
		t.Fatal("invalid disable notice or recipient")
	}
}

func checkNoticeChanges(t *testing.T, e audit.Entry, n notify.Notification, key string) {
	t.Helper()
	for k, v := range map[string]string{"notice.type": string(n.Type), "notice.dedupe-key": key, "working.remaining": "1"} {
		if !slices.ContainsFunc(e.Changes, func(c audit.Change) bool { return c.Key == k && c.New == v }) {
			t.Errorf("missing audit change %s", k)
		}
	}
}

func (s *disableReads) DisableBreakGlassWithNotice(
	ctx context.Context,
	id string,
	e audit.Entry,
	n notify.Notification,
) error {
	if s.failure != nil {
		return s.failure
	}
	return s.Store.DisableBreakGlassWithNotice(ctx, id, e, n)
}

func TestBreakGlassDisableFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		failure error
		code    string
	}{
		{errors.Join(principal.ErrBreakGlassNoticeFailed, notify.ErrInvalid), errcode.PrincipalBreakGlassNoticeFailed},
		{principal.ErrBreakGlassNoticeUnavailable, errcode.PrincipalBreakGlassNoticeUnavailable},
		{principal.ErrBreakGlassActorRefused, errcode.PrincipalBreakGlassNoticeRefused},
		{nil, errcode.PrincipalInvalid},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			h, s := disableHandlerLogged(t, false, 2, logger)
			s.failure = tc.failure
			s.invalidKind = tc.failure == nil
			before := len(serverEntries(t, s.Store))
			status, body := floorCall(t, h, http.MethodPost, floorPath(http.MethodPost, "prn-bg-a"), "operator-token")
			var got errorAnswer
			if status != 500 || json.Unmarshal([]byte(body), &got) != nil || got.Code != 500 ||
				got.ErrorCode != tc.code || got.Message != "The server could not change the break-glass account." {
				t.Fatalf("disable response = %d, want 500 with %s", status, tc.code)
			}
			checkNoDisable(t, s.Store)
			checkDisableFailureEntry(t, s.Store, before, tc.code)
			wantLines := 0
			if tc.failure != nil {
				wantLines = 1
			}
			checkDisableWarn(t, logs.String(), wantLines)
		})
	}
}

func checkDisableFailureEntry(t *testing.T, st *sqlite.Store, before int, code string) {
	t.Helper()
	entries := serverEntries(t, st)
	if len(entries) != before+1 {
		t.Fatal("want one audit entry")
	}
	e := entries[0]
	if e.Namespace != audit.ServerScope || e.Object != principal.Ref("prn-bg-a") ||
		e.Action != string(identity.ActionServerManagePrincipals) ||
		e.Outcome != audit.OutcomeFailure ||
		e.Reason != code ||
		len(e.Changes) != 0 {
		t.Fatal("incorrect disable failure entry")
	}
}

var errDisableLookup = errors.New("private lookup detail")

func TestBreakGlassDisableTargetReadFails(t *testing.T) {
	t.Parallel()
	h, s := disableHandler(t, false, 2)
	s.readErr = errDisableLookup
	before := len(serverEntries(t, s.Store))
	status, body := floorCall(t, h, http.MethodPost, floorPath(http.MethodPost, "prn-bg-a"), "operator-token")
	var got errorAnswer
	if status != http.StatusInternalServerError || json.Unmarshal([]byte(body), &got) != nil ||
		got != (errorAnswer{Code: 500, ErrorCode: errcode.ServerInternal, Message: "internal error"}) || s.reads != 1 {
		t.Fatal("want one target lookup and an opaque error")
	}
	checkNoDisable(t, s.Store)
	checkDisableFailureEntry(t, s.Store, before, "")
}

// checkDisableWarn counts the Warn lines of a refused break-glass disable.
// A store refusal writes one line that names the account. A stored kind that
// the handler refuses before the write writes none.
func checkDisableWarn(t *testing.T, logs string, want int) {
	t.Helper()
	n := 0
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		var rec struct {
			Level   string `json:"level"`
			Msg     string `json:"msg"`
			Account string `json:"account"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.Msg != "break-glass disable refused" {
			continue
		}
		if rec.Level != "WARN" || rec.Account != "prn-bg-a" {
			t.Fatalf("refusal log line = %q, want WARN with the account prn-bg-a", line)
		}
		n++
	}
	if n != want {
		t.Fatalf("%d refusal log lines, want %d", n, want)
	}
}

var errPrivateNamespace = errors.New("ns-private-read-canary")

func TestBreakGlassDisableMissingNamespace(t *testing.T) {
	t.Parallel()
	h, s := disableHandler(t, false, 2)
	canary := errPrivateNamespace.Error()
	s.failure = errors.Join(principal.ErrBreakGlassNoticeFailed, namespace.ErrNotFound, errPrivateNamespace)
	before := len(serverEntries(t, s.Store))
	status, body := floorCall(t, h, http.MethodPost, floorPath(http.MethodPost, "prn-bg-a"), "operator-token")
	var got errorAnswer
	const code = errcode.PrincipalBreakGlassNoticeFailed
	if status != http.StatusInternalServerError || json.Unmarshal([]byte(body), &got) != nil ||
		got != (errorAnswer{Code: 500, ErrorCode: code, Message: "The server could not change the break-glass account."}) {
		t.Fatal("want an opaque notice failure")
	}
	checkNoDisable(t, s.Store)
	checkDisableFailureEntry(t, s.Store, before, code)
	entry := fmt.Sprintf("%+v", serverEntries(t, s.Store)[0])
	if strings.Contains(entry, canary) || strings.Contains(body, canary) ||
		strings.Contains(s.log.String(), canary) || strings.Count(s.log.String(), "break-glass disable refused") != 1 {
		t.Fatal("want one refusal warning and no namespace read detail")
	}
}
