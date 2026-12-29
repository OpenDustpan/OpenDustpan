package changeorders_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/changeorders"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const uploadPath = "/api/dustpan/v1/namespaces/acme/units/ws-one/uploaded-plans"

const uploadRequestID = "0123456789abcdef0123456789abcdef"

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
	keys                                 []string
	key                                  idempotency.Key
	leaveAt                              string
	leave                                context.CancelFunc
	logs                                 bytes.Buffer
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
	if _, limited := ctx.Deadline(); !limited {
		s.t.Error("the audit write has no time limit")
	}
	if err := ctx.Err(); err != nil {
		return audit.Entry{}, fmt.Errorf("append: %w", err)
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
	if _, limited := ctx.Deadline(); !limited {
		s.t.Error("the audit write has no time limit")
	}
	return s.recordingAudit.AppendServer(ctx, e)
}

func (s *accessSpy) step(key string) error {
	s.trace += key
	if key == s.leaveAt {
		s.leave()
	}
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
	s.keys = []string{"upload-canary"}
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
		Logger:     slog.New(slog.NewTextHandler(&s.logs, nil)),
		Audit:      s,
	}
	mux := route.NewMux()
	var target changeorders.UploadTarget
	var ok bool
	mux.HandleFunc(
		"POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/uploaded-plans",
		func(w http.ResponseWriter, r *http.Request) {
			target, s.key, ok = access.Check(w, r)
		},
	)
	ctx, cancel := context.WithCancel(requestid.WithContext(s.t.Context(), uploadRequestID))
	defer cancel()
	s.leave = cancel
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, s.path, sealedBody{})
	req.Header.Set("User-Agent", "upload-test")
	req.Header.Set("Authorization", s.auth)
	if s.extra != "" {
		req.Header.Add("Authorization", s.extra)
	}
	for _, key := range s.keys {
		req.Header.Add("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return target, ok, rec
}

func (s *accessSpy) setActor(subject string, kind principal.Kind, owner namespace.Name) {
	s.person.Subject, s.person.Kind, s.person.Namespace = subject, kind, owner
	s.caller.Subject, s.caller.Kind = subject, identity.Kind(kind)
	if owner != "" && kind == principal.KindService {
		s.person = s.person.WithStoredName("ci-deploy")
	}
}

// ownedSubject is the subject of the stored principal of accessSpy when it is a
// service principal of a namespace.
const ownedSubject = principal.NamespaceSubjectPrefix + "prn-alice"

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
		{ownedSubject, principal.KindService, "acme"},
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
	s.checkLog("upload.audit")
}

// The client leaves during the check of the author grant.
func TestUploadAccessCanceledRequest(t *testing.T) {
	t.Parallel()
	s := newAccessSpy(t)
	s.deny, s.leaveAt = "A", "A"
	_, ok, rec := s.run()
	if ok {
		t.Fatal("a refused caller passed")
	}
	s.checkAnswer(rec, forbidden)
	s.checkAudit(forbidden)
	s.checkLog("")
}

// checkLog wants one line that names step, or no line for an empty step.
func (s *accessSpy) checkLog(step string) {
	s.t.Helper()
	got := s.logs.String()
	if step == "" {
		if got != "" {
			s.t.Errorf("log = %q, want none", got)
		}
		return
	}
	words := strings.Fields(got)
	if strings.Count(got, "\n") != 1 || !slices.Contains(words, "op="+step) ||
		!slices.Contains(words, "status=503") || strings.Contains(got, errUploadRead.Error()) {
		s.t.Errorf("log = %q, want one line for %s with no error text", got, step)
	}
}

func scopeNamespace(n namespace.Name) func(*identity.Scope) {
	return func(s *identity.Scope) { s.Namespaces = []identity.Object{identity.NamespaceObject(n)} }
}

func scopeCollection(n namespace.Name) func(*identity.Scope) {
	return func(s *identity.Scope) { s.Collections = []identity.Object{identity.CollectionObject(n, "infra")} }
}

// A grant on the namespace or on a collection needs the exact checks of the
// unit too. A grant on another namespace gives nothing.
func TestUploadAccessScopes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		set  func(*identity.Scope)
		ok   bool
	}{
		{"namespace", scopeNamespace("acme"), true},
		{"collection", scopeCollection("acme"), true},
		{"every", func(s *identity.Scope) { *s = identity.Every() }, true},
		{"other namespace", scopeNamespace("other"), false},
		{"other collection", scopeCollection("other"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newAccessSpy(t)
			s.scope.Units = nil
			tc.set(&s.scope)
			_, ok, rec := s.run()
			want := "TPDGNSURWAL"
			if !tc.ok {
				want = "TPDGNS"
				s.checkAnswer(rec, hidden)
			}
			if ok != tc.ok || s.trace != want {
				t.Fatalf("passed %v with calls %q, want %v with %q", ok, s.trace, tc.ok, want)
			}
		})
	}
}

// uploadStep names the step in the log for a lookup of the trace.
func uploadStep(key string) string {
	return map[string]string{
		"T": "upload.authenticate", "P": "upload.principal", "D": "upload.address", "G": "upload.namespace-grant",
		"N": "upload.namespace", "S": "upload.read-scope", "U": "upload.unit", "R": "upload.read-grant",
		"W": "upload.workspace", "A": "upload.author-grant", "L": "upload.plan-grant",
	}[key]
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
			s.checkLog(uploadStep(s.fail))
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
	e.SourceIP, e.UserAgent, e.RequestID = "192.0.2.1", "upload-test", uploadRequestID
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

func uploadPathID(id string) func(*accessSpy) {
	return func(s *accessSpy) { s.path = "/api/dustpan/v1/namespaces/acme/units/" + id + "/uploaded-plans" }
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
			"workload",
			"T",
			forbidden,
			func(s *accessSpy) { s.setActor("workload", principal.KindWorkload, "") },
		},
		{"stored workload", "TP", forbidden, func(s *accessSpy) {
			s.setActor("workload", principal.KindWorkload, "")
			s.caller.Kind = ""
		}},
		{"actor owner", "TP", forbidden, func(s *accessSpy) {
			s.setActor(ownedSubject, principal.KindService, "other")
		}},
		{"owned with a chosen subject", "TP", forbidden, func(s *accessSpy) {
			s.setActor("owned", principal.KindService, "acme")
		}},
		{"owned with another ID", "TP", forbidden, func(s *accessSpy) {
			s.setActor(principal.NamespaceSubjectPrefix+"prn-other", principal.KindService, "acme")
		}},
		{"owned subject with no owner", "TP", forbidden, func(s *accessSpy) {
			s.setActor(ownedSubject, principal.KindService, "")
		}},
		{"owned subject of a person", "T", forbidden, func(s *accessSpy) {
			s.setActor(ownedSubject, principal.KindPerson, "")
		}},
		{"owned subject with no ID", "T", forbidden, func(s *accessSpy) {
			s.setActor(principal.NamespaceSubjectPrefix, principal.KindService, "acme")
		}},
		{"folded owned subject", "T", forbidden, func(s *accessSpy) {
			s.setActor("NAMESPACE-PRINCIPAL:prn-alice", principal.KindService, "acme")
		}},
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
		{"other ID kind", "T", hidden, uploadPathID("st-one")},
		{"empty ID", "T", hidden, uploadPathID("ws-")},
		{"long ID", "T", hidden, uploadPathID("ws-" + strings.Repeat("a", 98))},
		{"no kind", "TP", forbidden, func(s *accessSpy) { s.caller.Kind, s.person.Kind = "", "" }},
		{"invalid name", "TPDGNSURW", hidden, func(s *accessSpy) {
			obj, err := identity.UnitObject("opentofu", "acme", "bad/name")
			if err != nil {
				s.t.Fatal(err)
			}
			s.unit, s.ws.Ref.Name = obj.WithUnitID("ws-one"), "bad/name"
		}},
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
