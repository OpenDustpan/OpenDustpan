package changeorders_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/changeorders"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const uploadPath = "/api/dustpan/v1/namespaces/acme/units/ws-one/uploaded-plans"

type sealedBody struct{}

func (sealedBody) Read([]byte) (int, error) { panic("read upload body") }

type accessSpy struct {
	fakeNamespaces
	recordingAudit

	t                                    *testing.T
	caller                               identity.Principal
	person                               principal.Principal
	ns                                   namespace.Namespace
	unit                                 identity.Object
	ws                                   workspace.Workspace
	scope                                identity.Scope
	trace, fail, deny, path, auth, extra string
}

var errUploadRead = errors.New("private-canary")

func (s *accessSpy) AuthenticateToken(ctx context.Context, token string) (identity.Principal, error) {
	if err := s.step("T"); err != nil {
		return identity.Principal{}, err
	}
	if _, err := (tokenAuthenticator{}).AuthenticateToken(ctx, token); err != nil {
		return identity.Principal{}, err
	}
	return s.caller, nil
}

func (s *accessSpy) GetPrincipalBySubject(_ context.Context, sub string) (principal.Principal, error) {
	if sub != s.caller.Subject {
		s.t.Fatal("wrong subject")
	}
	if s.deny == "P" {
		s.trace += "P"
		return principal.Principal{}, principal.ErrNotFound
	}
	return s.person, s.step("P")
}

func (s *accessSpy) GetNamespace(_ context.Context, n namespace.Name) (namespace.Namespace, error) {
	if n != "acme" {
		s.t.Fatal("wrong namespace")
	}
	if s.deny == "N" {
		s.trace += "N"
		return namespace.Namespace{}, namespace.ErrNotFound
	}
	return s.ns, s.step("N")
}

func (s *accessSpy) CheckAddress(_ context.Context, n namespace.Name) error {
	if n != "acme" {
		s.t.Fatal("wrong namespace")
	}
	if s.deny == "D" {
		s.trace += "D"
		return ipallow.ErrAddressNotAllowed
	}
	return s.step("D")
}

func (s *accessSpy) Authorize(_ context.Context, p identity.Principal, a identity.Action, o identity.Object) error {
	key := map[identity.Action]string{identity.ActionNamespaceRead: "G", identity.ActionChangeOrderRead: "R", identity.ActionChangeOrderAuthor: "A", identity.ActionUnitRunPlan: "L"}[a]
	want := s.unit
	if key == "G" {
		want = identity.NamespaceObject("acme")
	}
	if key == "" || p != s.caller || o != want {
		s.t.Fatal("wrong grant check")
	}
	return s.step(key)
}

func (s *accessSpy) ListObjects(_ context.Context, p identity.Principal, a identity.Action) (identity.Scope, error) {
	if p != s.caller || a != identity.ActionChangeOrderRead {
		s.t.Fatal("wrong scope check")
	}
	return s.scope, s.step("S")
}

func (s *accessSpy) UnitObjects(_ context.Context, ids []string) (map[string]identity.Object, error) {
	if len(ids) != 1 || ids[0] != "ws-one" {
		s.t.Fatal("wrong unit lookup")
	}
	return map[string]identity.Object{"ws-one": s.unit}, s.step("U")
}

func (s *accessSpy) GetWorkspaceByID(_ context.Context, id workspace.ID) (workspace.Workspace, error) {
	if id != "ws-one" {
		s.t.Fatal("wrong workspace lookup")
	}
	if s.deny == "W" {
		s.trace += "W"
		return workspace.Workspace{}, workspace.ErrNotFound
	}
	return s.ws, s.step("W")
}

func (s *accessSpy) Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if fence != s.ns.Fence() || e.Namespace != s.ns.Name {
		s.t.Fatal("wrong audit fence")
	}
	entry, err := s.recordingAudit.Append(ctx, fence, e)
	if s.fail == "audit" {
		return audit.Entry{}, errUploadRead
	}
	return entry, err
}

func (s *accessSpy) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	if e.Namespace != audit.ServerScope {
		s.t.Fatal("wrong server scope")
	}
	return s.recordingAudit.AppendServer(ctx, e)
}

func (s *accessSpy) step(key string) error {
	s.trace += key
	if key == s.fail {
		return errUploadRead
	}
	if key == s.deny {
		return identity.ErrDenied
	}
	return nil
}

func uploadNow() time.Time { return time.Unix(1700000000, 0).UTC() }

func uploadObject(t *testing.T, tool string, n namespace.Name) identity.Object {
	t.Helper()
	obj, err := identity.UnitObject(tool, n, "one")
	if err != nil {
		t.Fatal(err)
	}
	return obj.WithUnitID("ws-one")
}

func newAccessSpy(t *testing.T) *accessSpy {
	t.Helper()
	var s accessSpy
	s.t = t
	s.path, s.auth = uploadPath, "Bearer tok-alice"
	var err error
	s.caller, err = tokenAuthenticator{}.AuthenticateToken(t.Context(), "tok-alice")
	if err != nil {
		t.Fatal(err)
	}
	s.caller.Credential = identity.CredentialAccessToken
	s.caller.TokenID = "token-one"
	s.person, err = fakePeople{}.GetPrincipalBySubject(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	s.person.Source = principal.SourceLocal
	s.ns.ID, s.ns.Name, s.ns.FailoverVersion, s.ns.PrimaryInstallation = "ns-acme", "acme", 1, "test-region"
	s.unit = uploadObject(t, "opentofu", "acme")
	s.ws.ID, s.ws.NamespaceID = "ws-one", s.ns.ID
	s.ws.Ref = workspace.Ref{Namespace: "acme", Name: "one"}
	s.scope.Units = []identity.Object{s.unit}
	return &s
}

func (s *accessSpy) run() (changeorders.UploadTarget, bool, *httptest.ResponseRecorder) {
	ns, err := namespace.NewService(namespace.Config{Store: s, Now: uploadNow, Installation: "test-region"})
	if err != nil {
		s.t.Fatal(err)
	}
	access := changeorders.UploadAccess{
		Addresses: s, Tokens: s,
		People:     s,
		Grants:     s,
		Namespaces: ns,
		Units:      s,
		Now:        uploadNow,
		Logger:     slog.Default(),
		Audit:      s,
	}
	mux := route.NewMux()
	var target changeorders.UploadTarget
	var ok bool
	mux.HandleFunc(
		"POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/uploaded-plans",
		func(w http.ResponseWriter, r *http.Request) {
			target, ok = access.Check(w, r)
		},
	)
	req := httptest.NewRequestWithContext(s.t.Context(), http.MethodPost, s.path, sealedBody{})
	req.Header.Set("Authorization", s.auth)
	if s.extra != "" {
		req.Header.Add("Authorization", s.extra)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return target, ok, rec
}

func (s *accessSpy) setActor(subject string, kind principal.Kind, owner namespace.Name) {
	s.person.Subject, s.person.Kind, s.person.Namespace = subject, kind, owner
	s.caller.Subject, s.caller.Kind = subject, identity.Kind(kind)
}

func TestUploadAccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		subject string
		kind    principal.Kind
		owner   namespace.Name
	}{
		{"alice", principal.KindPerson, ""},
		{"local:lus-one", principal.KindPerson, ""},
		{principal.DemoSubject, principal.KindPerson, ""},
		{principal.DevAdminSubject, principal.KindPerson, ""},
		{"service", principal.KindService, ""},
		{"owned", principal.KindService, "acme"},
		{"workload", principal.KindWorkload, ""},
	} {
		t.Run(tc.subject, func(t *testing.T) {
			t.Parallel()
			s := newAccessSpy(t)
			s.setActor(tc.subject, tc.kind, tc.owner)
			target, ok, rec := s.run()
			want := changeorders.UploadTarget{
				Actor: changeorder.Actor{
					PrincipalID: "prn-alice",
					Subject:     s.caller.Subject,
					Kind:        s.caller.Kind,
					Agent:       "",
				},
				Namespace: s.ns,
				Unit:      s.unit,
			}
			if !ok || !reflect.DeepEqual(target, want) || s.trace != "TPDGNSURWAL" || len(s.entries) != 0 ||
				rec.Body.Len() != 0 ||
				len(rec.Header()) != 0 {
				t.Fatalf("target %+v, calls %s, answer %s", target, s.trace, rec.Body)
			}
		})
	}
	rig := newRig(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, uploadPath, sealedBody{})
	out := httptest.NewRecorder()
	rig.handler.ServeHTTP(out, req)
	if out.Code != http.StatusNotFound {
		t.Fatalf("production status %d", out.Code)
	}
}

type uploadCase struct {
	name, trace, code string
	change            func(*accessSpy)
}

const (
	hidden     = "upload.unavailable"
	forbidden  = "upload.forbidden"
	failed     = "upload.unavailable-service"
	unauth     = "auth.unauthenticated"
	planNeeded = "upload.plan-required"
)

func TestUploadAccessAuditFailure(t *testing.T) {
	t.Parallel()
	s := newAccessSpy(t)
	s.deny, s.fail = "A", "audit"
	target, ok, rec := s.run()
	var empty changeorders.UploadTarget
	if ok || !reflect.DeepEqual(target, empty) || s.trace != "TPDGNSURWA" {
		t.Fatalf("target %+v, calls %q", target, s.trace)
	}
	s.checkAnswer(rec, failed)
	s.checkAudit(forbidden)
}

func TestUploadAccessDenied(t *testing.T) {
	t.Parallel()
	for _, tc := range uploadCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newAccessSpy(t)
			tc.change(s)
			target, ok, rec := s.run()
			var empty changeorders.UploadTarget
			if ok || !reflect.DeepEqual(target, empty) || s.trace != tc.trace {
				t.Fatalf("target %+v, calls %q, want %q", target, s.trace, tc.trace)
			}
			s.checkAnswer(rec, tc.code)
			s.checkAudit(tc.code)
		})
	}
}

func (s *accessSpy) checkAnswer(rec *httptest.ResponseRecorder, code string) {
	s.t.Helper()
	status := map[string]int{unauth: 401, hidden: 404, forbidden: 403, planNeeded: 403, failed: 503}[code]
	message := map[string]string{unauth: "unauthenticated", hidden: "Unit unavailable.", forbidden: "Upload forbidden.", planNeeded: "unit:run-plan needed on the unit. Ask a namespace administrator for the grant.", failed: "Retry with the same key."}[code]
	want := fmt.Sprintf("{\"message\":%q,\"code\":%d,\"errorCode\":%q}\n", message, status, code)
	if rec.Code != status || rec.Body.String() != want || len(rec.Header()) != 2 ||
		rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Cache-Control") != "no-store" {
		s.t.Errorf("got %d %v %q want %q", rec.Code, rec.Header(), rec.Body.String(), want)
	}
}

func (s *accessSpy) checkAudit(code string) {
	s.t.Helper()
	if code == unauth || s.fail == "T" {
		if len(s.entries) != 0 {
			s.t.Error("upload audit before authentication")
		}
		return
	}
	var e audit.Entry
	e.At, e.Subject, e.TokenID, e.JobID = uploadNow(), s.caller.Subject, s.caller.TokenID, s.caller.JobID
	if s.caller.Kind.Known() {
		e.PrincipalKind = string(s.caller.Kind)
	}
	e.Channel, e.Kind, e.Action, e.Reason = audit.ChannelAPI, audit.KindChange, "plan.upload", code
	e.Outcome = audit.OutcomeDenied
	if code == failed {
		e.Outcome = audit.OutcomeFailure
	}
	e.Namespace, e.Object = audit.ServerScope, identity.ServerObject().String()
	if len(s.trace) > 5 {
		e.Namespace, e.Object = "acme", identity.NamespaceObject("acme").String()
	}
	if len(s.trace) >= 10 {
		e.Object, e.ObjectID = s.unit.String(), "ws-one"
	}
	if err := e.Validate(); err != nil {
		s.t.Fatal(err)
	}
	if !reflect.DeepEqual(s.entries, []audit.Entry{e}) {
		s.t.Errorf("audit %+v want %+v", s.entries, e)
	}
}

// The trace records token, principal, address, namespace grant, namespace,
// read scope, unit, read grant, workspace, author grant and plan grant in order.
func uploadCases() []uploadCase {
	cases := make([]uploadCase, 0, 55)
	cases = append(cases, []uploadCase{
		{"unknown kind", "T", forbidden, func(s *accessSpy) { s.caller.Kind = "unknown" }},
		{"unknown credential", "T", forbidden, func(s *accessSpy) { s.caller.Credential = "unknown" }},
		{"unknown live kind", "TP", forbidden, func(s *accessSpy) { s.caller.Kind = ""; s.person.Kind = "unknown" }},
		{
			"other scope namespace",
			"TPDGNS",
			hidden,
			func(s *accessSpy) { s.scope.Units[0] = uploadObject(s.t, "opentofu", "other") },
		},
		{
			"other scope tool",
			"TPDGNS",
			hidden,
			func(s *accessSpy) { s.scope.Units[0] = uploadObject(s.t, "pulumi", "acme") },
		},
		{"no bearer", "", unauth, func(s *accessSpy) { s.auth = "" }},
		{
			"service subject",
			"T",
			forbidden,
			func(s *accessSpy) {
				s.setActor(identity.NamespaceServiceSubject("acme"), principal.KindService, "acme")
			},
		},
		{"empty subject", "T", unauth, func(s *accessSpy) { s.caller.Subject = "" }},
		{"address", "TPD", forbidden, func(s *accessSpy) { s.deny = "D" }},
		{"no scope ID", "TPDGNS", hidden, func(s *accessSpy) { s.scope.Units[0] = s.unit.WithUnitID("") }},
		{"duplicate", "", unauth, func(s *accessSpy) { s.extra = s.auth }},
		{"session", "T", forbidden, func(s *accessSpy) { s.caller.Credential = identity.CredentialSession }},
		{"scheme", "", unauth, func(s *accessSpy) { s.auth = "token tok-alice" }},
		{"bad token", "T", unauth, func(s *accessSpy) { s.auth = "Bearer invalid" }},
		{
			"wildcard",
			"T",
			hidden,
			func(s *accessSpy) { s.path = "/api/dustpan/v1/namespaces/*/units/ws-one/uploaded-plans" },
		},
		{"job", "T", forbidden, func(s *accessSpy) { s.caller.Credential = identity.CredentialJobToken }},
		{"job claim", "T", forbidden, func(s *accessSpy) { s.caller.JobID = "job-one" }},
		{"trust", "T", forbidden, func(s *accessSpy) { s.caller.Credential = identity.CredentialTrustToken }},
		{"agent", "T", forbidden, func(s *accessSpy) { s.caller.Kind = identity.KindAgent }},
		{"missing actor", "TP", forbidden, func(s *accessSpy) { s.deny = "P" }},
		{"disabled", "TP", forbidden, func(s *accessSpy) { s.person.DisabledAt = uploadNow() }},
		{"subject", "TP", forbidden, func(s *accessSpy) { s.person.Subject = "canary" }},
		{"actor ID", "TP", forbidden, func(s *accessSpy) { s.person.ID = "" }},
		{
			"stored agent",
			"TP",
			forbidden,
			func(s *accessSpy) { s.caller.Kind = ""; s.person.Kind = principal.KindAgent },
		},
		{"stale kind", "TP", forbidden, func(s *accessSpy) { s.person.Kind = principal.KindService }},
		{"owned person", "TP", forbidden, func(s *accessSpy) { s.person.Namespace = "acme" }},
		{
			"owned workload",
			"TP",
			forbidden,
			func(s *accessSpy) { s.setActor("workload", principal.KindWorkload, "acme") },
		},
		{"actor owner", "TP", forbidden, func(s *accessSpy) { s.setActor("owned", principal.KindService, "other") }},
		{
			"reserved agent",
			"T",
			forbidden,
			func(s *accessSpy) { s.setActor(principal.AgentSubject, principal.KindPerson, "") },
		},
		{
			"malformed subject",
			"T",
			forbidden,
			func(s *accessSpy) { s.setActor("bad subject", principal.KindPerson, "") },
		},
		{"unknown dev", "T", forbidden, func(s *accessSpy) { s.setActor("dev:other", principal.KindPerson, "") }},
		{
			"malformed local",
			"T",
			forbidden,
			func(s *accessSpy) { s.setActor("local:bad id", principal.KindPerson, "") },
		},
		{"empty local", "T", forbidden, func(s *accessSpy) { s.setActor("local:", principal.KindPerson, "") }},
		{"folded local", "T", forbidden, func(s *accessSpy) { s.setActor("LOCAL:lus-one", principal.KindPerson, "") }},
		{
			"local service",
			"T",
			forbidden,
			func(s *accessSpy) { s.setActor("local:lus-one", principal.KindService, "") },
		},
		{"stored demo service", "TP", forbidden, func(s *accessSpy) {
			s.setActor(principal.DemoSubject, principal.KindService, "")
			s.caller.Kind = ""
		}},
		{"external local", "TP", forbidden, func(s *accessSpy) {
			s.setActor("local:lus-one", principal.KindPerson, "")
			s.person.Source = principal.SourceOIDC
		}},
		{"bootstrap", "T", forbidden, func(s *accessSpy) { s.setActor("admin-1", principal.KindPerson, "") }},
		{
			"housekeeping subject",
			"T",
			forbidden,
			func(s *accessSpy) { s.setActor("housekeeping:one", principal.KindService, "") },
		},
		{"housekeeping ID", "TP", forbidden, func(s *accessSpy) { s.person.ID = "prn-housekeeping-one" }},
		{"builtin source", "TP", forbidden, func(s *accessSpy) { s.person.Source = principal.SourceBuiltin }},
		{"namespace read", "TPDG", hidden, func(s *accessSpy) { s.deny = "G" }},
		{"missing namespace", "TPDGN", hidden, func(s *accessSpy) { s.deny = "N" }},
		{"namespace ID", "TPDGN", hidden, func(s *accessSpy) { s.ns.ID = "bad" }},
		{"namespace name", "TPDGN", hidden, func(s *accessSpy) { s.ns.Name = "other" }},
		{"inactive fence", "TPDGN", hidden, func(s *accessSpy) { s.ns.FailoverVersion = 0 }},
		{
			"bad ID",
			"T",
			hidden,
			func(s *accessSpy) { s.path = "/api/dustpan/v1/namespaces/acme/units/ws-!/uploaded-plans" },
		},
		{"no read scope", "TPDGNS", hidden, func(s *accessSpy) { s.scope.Units = nil }},
		{"other grant", "TPDGNS", hidden, func(s *accessSpy) { s.scope.Units[0] = s.unit.WithUnitID("ws-other") }},
		{"missing unit", "TPDGNSU", hidden, func(s *accessSpy) { s.unit = identity.Object{} }},
		{"foreign unit", "TPDGNSU", hidden, func(s *accessSpy) { s.unit = uploadObject(s.t, "opentofu", "other") }},
		{"wrong tool", "TPDGNSU", hidden, func(s *accessSpy) { s.unit = uploadObject(s.t, "pulumi", "acme") }},
		{"unit claim", "TPDGNSU", hidden, func(s *accessSpy) { s.unit = s.unit.WithUnitID("ws-other") }},
		{"read revoked", "TPDGNSUR", hidden, func(s *accessSpy) { s.deny = "R" }},
		{"deleted", "TPDGNSURW", hidden, func(s *accessSpy) { s.deny = "W" }},
		{"restored", "TPDGNSURW", hidden, func(s *accessSpy) { s.ws.NamespaceID = "ns-old" }},
		{"foreign owner", "TPDGNSURW", hidden, func(s *accessSpy) { s.ws.Ref.Namespace = "other" }},
		{"renamed", "TPDGNSURW", hidden, func(s *accessSpy) { s.ws.Ref.Name = "other" }},
		{"workspace ID", "TPDGNSURW", hidden, func(s *accessSpy) { s.ws.ID = "ws-other" }},
		{"author", "TPDGNSURWA", forbidden, func(s *accessSpy) { s.deny = "A" }},
		{"plan", "TPDGNSURWAL", planNeeded, func(s *accessSpy) { s.deny = "L" }},
	}...)
	const steps = "TPDGNSURWAL"
	for i := range len(steps) {
		key := steps[i : i+1]
		cases = append(cases, uploadCase{"failure " + key, steps[:i+1], failed, func(s *accessSpy) { s.fail = key }})
	}
	return cases
}
