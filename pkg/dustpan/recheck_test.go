package dustpan_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// recheckServer is a full server with the console session and one access token of
// a site administrator who has the role from a grant only.
type recheckServer struct {
	handler http.Handler
	store   *sqlite.Store
	blobs   *fs.Store
	clock   *refusalClock
	login   consoleLogin
	// flush waits for the entries that the server writes after the answer.
	flush   func(context.Context)
	secret  string
	tokenID string
}

func newRecheckServer(t *testing.T, extra ...dustpan.Option) recheckServer {
	t.Helper()

	st, blobs, authn := serverPortsAt(t, sqlitetest.Path(t))

	return recheckServerOn(t, st, blobs, authn, extra...)
}

// recheckServerOn returns the server on the ports of a test.
func recheckServerOn(
	t *testing.T, st *sqlite.Store, blobs *fs.Store, authn *identity.StaticToken, extra ...dustpan.Option,
) recheckServer {
	t.Helper()

	clock := &refusalClock{mu: sync.Mutex{}, now: time.Date(2026, time.October, 14, 12, 0, 0, 0, time.UTC)}

	options := append(fullServerOptions(t, st, blobs, authn), dustpan.WithClock(clock.Now),
		dustpan.WithIdempotencyStore(st.Idempotency(testWrapper(t))))
	options = append(append(options, signInOptions(t, st)...), extra...)

	srv, err := dustpan.NewServer(options...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	s := recheckServer{
		handler: startedHandler(t, srv), store: st, blobs: blobs, clock: clock,
		login: loginFor(t, st, consolePerson, clock.Now), flush: srv.FlushDenials, secret: "", tokenID: "",
	}

	s.addSecondAdministrator(t)
	s.must(t, s.console(t, http.MethodPost, "/api/server/namespaces", strings.NewReader(`{"name":"acme"}`)))

	var made struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}

	body := `{"name":"laptop","expiresAt":"` + clock.Now().Add(24*time.Hour).UTC().Format(time.RFC3339) + `"}`

	rec := s.must(t, s.console(t, http.MethodPost, "/api/dustpan/v1/me/tokens", strings.NewReader(body)))
	if err := json.Unmarshal(rec.Body.Bytes(), &made); err != nil || made.Secret == "" || made.ID == "" {
		t.Fatalf("token answer: %v", err)
	}

	s.secret, s.tokenID = made.Secret, made.ID

	return s
}

// addSecondAdministrator adds one more site administrator: the store does not
// remove the last one.
func (s recheckServer) addSecondAdministrator(t *testing.T) {
	t.Helper()

	at := s.clock.Now()
	person := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-second", Subject: "second",
		DisplayName: "second", Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "",
		GroupCount: 0, BreakGlass: false,
	}

	if err := s.store.CreatePrincipal(t.Context(), person, s.entry(principal.Ref(person.ID))); err != nil {
		t.Fatalf("make the second administrator: %v", err)
	}

	grant := access.Grant{
		ExpiresAt: nil, CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: "grt-second",
		Role: access.RoleSiteAdministrator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: person.ID},
	}
	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}

	if err := s.store.CreateGrant(t.Context(), grant, fence, s.entry(access.GrantRef(grant)), nil); err != nil {
		t.Fatalf("make the second grant: %v", err)
	}
}

// lockState takes the lock that a write of the http backend needs.
func (s recheckServer) lockState(t *testing.T) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), "LOCK", "/tofu/state/acme/web",
		strings.NewReader(`{"ID":"lock-1","Operation":"OperationTypeApply","Who":"test","Version":"1.9.0"}`))
	req.Header.Set("Authorization", "Bearer "+s.secret)

	if rec := s.do(req); rec.Code != http.StatusOK {
		t.Fatalf("LOCK = %d %s", rec.Code, rec.Body)
	}
}

// console returns a request with the console session.
func (s recheckServer) console(t *testing.T, method, path string, body io.Reader) *http.Request {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, path, body)
	req.AddCookie(s.login.cookie)
	req.Header.Set(dustpanCSRFHeader, s.login.csrf)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Content-Type", "application/json")

	return req
}

func (s recheckServer) do(req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)

	return rec
}

func (s recheckServer) must(t *testing.T, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()

	rec := s.do(req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("%s %s = %d %s, want 201", req.Method, req.URL.Path, rec.Code, rec.Body)
	}

	return rec
}

// entry returns the audit entry of a change that another caller makes.
func (s recheckServer) entry(object string) audit.Entry {
	var e audit.Entry

	e.At, e.Namespace, e.Subject, e.Action = s.clock.Now(), audit.ServerScope, "other-admin", "test:change"
	e.Object, e.Channel, e.Kind, e.Outcome = object, audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess

	return e
}

// denied returns the denied entries of action in scope.
func (s recheckServer) denied(t *testing.T, scope namespace.Name, action string) []audit.Entry {
	t.Helper()

	s.flush(t.Context())

	entries, err := s.store.List(t.Context(), scope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	var out []audit.Entry

	for i := range entries.Entries {
		if e := entries.Entries[i]; e.Outcome == audit.OutcomeDenied && e.Action == action {
			out = append(out, e)
		}
	}

	return out
}

// refusals returns each entry, on the installation and on the namespace acme, whose
// outcome is not a success.
func (s recheckServer) refusals(t *testing.T) []audit.Entry {
	t.Helper()

	s.flush(t.Context())

	return refusalsIn(t, s.store)
}

// refusals is recheckServer.refusals for the server of the job tokens.
func (e gateEnv) refusals(t *testing.T) []audit.Entry {
	t.Helper()

	e.f.srv.FlushDenials(t.Context())

	return refusalsIn(t, e.f.store)
}

func refusalsIn(t *testing.T, st *sqlite.Store) []audit.Entry {
	t.Helper()

	var out []audit.Entry

	for _, scope := range []namespace.Name{audit.ServerScope, "acme"} {
		entries, err := st.List(t.Context(), scope, audit.Page{Size: audit.MaxPageSize, Before: 0})
		if err != nil {
			t.Fatalf("list audit: %v", err)
		}

		for i := range entries.Entries {
			if entries.Entries[i].Outcome != audit.OutcomeSuccess {
				out = append(out, entries.Entries[i])
			}
		}
	}

	return out
}

// slowBody runs during before its last byte arrives.
type slowBody struct {
	first, last io.Reader
	during      func()
	once        sync.Once
}

func newSlowBody(text string, during func()) *slowBody {
	return &slowBody{
		first: strings.NewReader(text[:len(text)-1]), last: strings.NewReader(text[len(text)-1:]),
		during: during, once: sync.Once{},
	}
}

func (b *slowBody) Read(p []byte) (int, error) {
	if n, err := b.first.Read(p); err == nil {
		return n, nil
	}

	b.once.Do(b.during)

	n, err := b.last.Read(p)
	if err != nil {
		return n, io.EOF
	}

	return n, nil
}

// removeGrant removes each grant of the administrator: the role on the
// installation, and the role that the creator of a namespace gets on it.
func (s recheckServer) removeGrant(t *testing.T) {
	t.Helper()

	listed, _, err := s.store.ListGrantsOn(t.Context(), identity.NamespaceObject("acme"),
		access.GrantQuery{AfterSubject: "", AfterRole: "", Subject: "", Role: "", Limit: 100})
	if err != nil {
		t.Errorf("list the grants: %v", err)
	}

	for i := range listed {
		g := listed[i].Grant
		if g.Subject.ID != consolePerson {
			continue
		}

		e := s.entry(access.GrantRef(g))
		e.Namespace = "acme"

		fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}
		if revokeErr := s.store.RevokeGrant(t.Context(), g.ID, fence, e, nil); revokeErr != nil {
			t.Errorf("remove the grant on the namespace: %v", revokeErr)
		}
	}

	err = s.store.RevokeGrant(t.Context(), "grt-fresh-console", namespace.Fence{Namespace: "", FailoverVersion: 0},
		s.entry("grant:grt-fresh-console"), nil)
	if err != nil {
		t.Errorf("remove the grant on the installation: %v", err)
	}
}

// onlyGroup leaves the administrator the role from one group only.
func (s recheckServer) onlyGroup(t *testing.T) {
	t.Helper()

	at := s.clock.Now()
	group := principal.Group{
		CreatedAt: at, UpdatedAt: at, ID: "grp-late", Name: "late", Description: "", Source: principal.SourceLocal,
		MemberCount: 0, ClosedToIdentityProvider: false,
	}

	if err := s.store.CreateGroup(t.Context(), group, s.entry("group:grp-late")); err != nil {
		t.Fatalf("make the group: %v", err)
	}

	member := principal.Membership{
		AddedAt: at, SuspendedAt: time.Time{}, GroupID: group.ID, PrincipalID: consolePerson,
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	}
	allowCheck := principal.MemberCheck(func(context.Context, principal.GroupReads) error { return nil })

	if err := s.store.AddMember(t.Context(), member, s.entry("group:grp-late"), allowCheck, nil); err != nil {
		t.Fatalf("add the member: %v", err)
	}

	grant := access.Grant{
		ExpiresAt: nil, CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: "grt-late",
		Role: access.RoleSiteAdministrator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectGroup, ID: group.ID},
	}
	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}

	if err := s.store.CreateGrant(t.Context(), grant, fence, s.entry(access.GrantRef(grant)), nil); err != nil {
		t.Fatalf("make the grant of the group: %v", err)
	}

	s.removeGrant(t)
}

func (s recheckServer) disable(t *testing.T) {
	t.Helper()

	if err := s.store.DisablePrincipal(t.Context(), consolePerson, s.entry(principal.Ref(consolePerson))); err != nil {
		t.Errorf("disable: %v", err)
	}
}

// sessionEnding is one way to lose the session or the right during a body, and the
// answer. An empty action writes no denied entry.
type sessionEnding struct {
	before     func(recheckServer, *testing.T)
	during     func(*testing.T, recheckServer)
	name, code string
	action     string
	status     int
}

func sessionEndings() []sessionEnding {
	return []sessionEnding{
		{
			name: "nothing", status: http.StatusCreated, code: "", action: "", before: nil,
			during: func(*testing.T, recheckServer) {},
		},
		{
			name: "sign-out", before: nil, status: http.StatusUnauthorized, code: "session.ended",
			action: session.ActionAuthenticate,
			during: func(t *testing.T, s recheckServer) {
				t.Helper()

				if rec := s.do(s.console(t, http.MethodPost, "/api/server/sign-out", http.NoBody)); rec.Code >= 300 {
					t.Errorf("sign-out = %d %s", rec.Code, rec.Body)
				}
			},
		},
		{
			name: "new generation", before: nil, status: http.StatusUnauthorized, code: "session.ended",
			action: session.ActionAuthenticate,
			during: func(t *testing.T, s recheckServer) {
				t.Helper()

				_, err := s.store.BumpGeneration(
					t.Context(), consolePerson, session.BumpAdministrator, 0, s.entry(principal.Ref(consolePerson)),
				)
				if err != nil {
					t.Errorf("bump: %v", err)
				}
			},
		},
		{
			name: "disabled person", before: nil, status: http.StatusUnauthorized, code: "session.ended",
			action: session.ActionAuthenticate,
			during: func(t *testing.T, s recheckServer) { t.Helper(); s.disable(t) },
		},
		{
			name: "idle limit", before: nil, status: http.StatusUnauthorized, code: "session.ended",
			action: session.ActionAuthenticate,
			during: func(_ *testing.T, s recheckServer) { s.clock.Advance(session.DefaultIdle + time.Minute) },
		},
		{
			name: "removed grant", before: nil, status: http.StatusForbidden, code: "access.denied",
			action: "server:manage-principals",
			during: func(t *testing.T, s recheckServer) { t.Helper(); s.removeGrant(t) },
		},
		{
			// The request keeps the groups that it read before the body.
			name: "removed member", status: http.StatusForbidden, code: "access.denied",
			action: "server:manage-principals", before: recheckServer.onlyGroup,
			during: func(t *testing.T, s recheckServer) {
				t.Helper()

				err := s.store.RemoveMember(t.Context(), "grp-late", consolePerson, s.entry("group:grp-late"))
				if err != nil {
					t.Errorf("remove the member: %v", err)
				}
			},
		},
	}
}

// TestSessionThatEndsDuringTheBody proves that a write does not happen when the
// caller loses the session or the right after the request starts and before its
// last byte arrives.
func TestSessionThatEndsDuringTheBody(t *testing.T) {
	t.Parallel()

	for _, tc := range sessionEndings() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newRecheckServer(t)
			tc.checkWrite(t, s)
			tc.checkEntry(t, s)
		})
	}
}

// checkWrite sends the write and checks its answer and its effect.
func (tc sessionEnding) checkWrite(t *testing.T, s recheckServer) {
	t.Helper()

	if tc.before != nil {
		tc.before(s, t)
	}

	body := newSlowBody(`{"subject":"late","kind":"service"}`, func() { tc.during(t, s) })
	rec := s.do(s.console(t, http.MethodPost, "/api/server/principals", body))

	if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
		t.Errorf("answer = %d %s, want %d %s", rec.Code, rec.Body, tc.status, tc.code)
	}

	_, err := s.store.GetPrincipalBySubject(t.Context(), "late")
	if made := err == nil; made != (tc.status == http.StatusCreated) {
		t.Errorf("the principal exists: %t (%v)", made, err)
	}
}

// checkEntry checks the denied entry, and that the session stays ended.
func (tc sessionEnding) checkEntry(t *testing.T, s recheckServer) {
	t.Helper()

	if tc.action == "" {
		return
	}

	if got := s.denied(t, audit.ServerScope, tc.action); len(got) != 1 || got[0].Subject != consoleSubject ||
		got[0].RequestID == "" || got[0].SourceIP == "" {
		t.Errorf("denied entries of %s = %+v, want one", tc.action, got)
	}

	if all := s.refusals(t); len(all) != 1 {
		t.Errorf("entries of the refused request = %+v, want one", all)
	}

	// The late request must not make the session live again.
	if tc.name == "idle limit" {
		code := s.do(s.console(t, http.MethodGet, "/api/server/principals", http.NoBody)).Code
		if code != http.StatusUnauthorized {
			t.Errorf("a request after the idle limit = %d, want 401", code)
		}
	}
}

// recheckTokenRoute is one write of one API with an access token.
type recheckTokenRoute struct {
	made                             func(*testing.T, recheckServer) bool
	name, path, scheme, body, answer string
	status                           int
	// denied is the answer after the removal of the grant. The API for
	// OpenTofu hides an object that the caller cannot read.
	denied int
}

func recheckTokenRoutes() []recheckTokenRoute {
	return []recheckTokenRoute{
		{
			name: "http backend", path: "/tofu/state/acme/web?ID=lock-1", scheme: "Bearer", status: http.StatusOK,
			denied: http.StatusForbidden,
			body:   `{"version":4,"terraform_version":"1.9.0","serial":1,"lineage":"l-1","outputs":{},"resources":[]}`,
			answer: "text/plain", made: hasState,
		},
		{
			name: "tfe", path: "/api/v2/organizations/acme/workspaces", scheme: "Bearer", status: http.StatusCreated,
			denied: http.StatusNotFound,
			body:   `{"data":{"type":"workspaces","attributes":{"name":"web"}}}`, answer: "application/vnd.api+json",
			made: hasWorkspace,
		},
		{
			name: "pulumi", path: "/api/stacks/acme/web", scheme: "token", status: http.StatusOK,
			denied: http.StatusForbidden,
			body:   `{"stackName":"prod"}`, answer: "application/json", made: hasStack,
		},
	}
}

// tokenEnding is one way to lose the token or the right during a body. A nil during
// changes nothing.
type tokenEnding struct {
	during func(*testing.T, recheckServer)
	name   string
	// keepsToken is true when the token stays valid.
	keepsToken bool
}

func tokenEndings() []tokenEnding {
	return []tokenEnding{
		{name: "nothing", keepsToken: true, during: nil},
		{name: "revoked token", keepsToken: false, during: func(t *testing.T, s recheckServer) {
			t.Helper()

			err := s.store.RevokeToken(t.Context(), s.tokenID, s.entry(accesstoken.TokenRef(consolePerson, s.tokenID)))
			if err != nil {
				t.Errorf("revoke: %v", err)
			}
		}},
		{
			name: "expired token", keepsToken: false,
			during: func(_ *testing.T, s recheckServer) { s.clock.Advance(25 * time.Hour) },
		},
		{
			name: "disabled person", keepsToken: false,
			during: func(t *testing.T, s recheckServer) { t.Helper(); s.disable(t) },
		},
		{
			name: "removed grant", keepsToken: true,
			during: func(t *testing.T, s recheckServer) { t.Helper(); s.removeGrant(t) },
		},
	}
}

// TestTokenThatEndsDuringTheBody proves the same for an access token, with the
// error form of each API, and for a state that streams into the blob store.
func TestTokenThatEndsDuringTheBody(t *testing.T) {
	t.Parallel()

	for _, route := range recheckTokenRoutes() {
		for _, ending := range tokenEndings() {
			t.Run(route.name+"/"+ending.name, func(t *testing.T) {
				t.Parallel()

				s := newRecheckServer(t)
				if route.name == "http backend" {
					s.lockState(t)
				}

				if ending.during == nil {
					route.checkAccepted(t, s)
				} else {
					route.checkRefused(t, s, ending)
				}
			})
		}
	}
}

// send sends the write of the route, and runs during before its last byte.
func (route recheckTokenRoute) send(t *testing.T, s recheckServer, during func()) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, route.path, newSlowBody(route.body, during))
	req.Header.Set("Authorization", route.scheme+" "+s.secret)
	req.Header.Set("Content-Type", "application/json")

	return s.do(req)
}

func (route recheckTokenRoute) checkAccepted(t *testing.T, s recheckServer) {
	t.Helper()

	if rec := route.send(t, s, func() {}); rec.Code != route.status || !route.made(t, s) {
		t.Errorf("answer = %d %s, want %d and the object", rec.Code, rec.Body, route.status)
	}
}

func (route recheckTokenRoute) checkRefused(t *testing.T, s recheckServer, ending tokenEnding) {
	t.Helper()

	before := blobKeys(t, s.blobs)
	rec := route.send(t, s, func() { ending.during(t, s) })

	want := http.StatusUnauthorized
	if ending.keepsToken {
		want = route.denied
	}

	form := rec.Header().Get("Content-Type")
	if rec.Code != want || !strings.HasPrefix(form, route.answer) {
		t.Errorf("answer = %d %q %s, want %d %s", rec.Code, form, rec.Body, want, route.answer)
	}

	if route.made(t, s) {
		t.Error("the refused request made the object")
	}

	if after := blobKeys(t, s.blobs); after != before {
		t.Errorf("blobs after the refusal = %q, want %q", after, before)
	}

	if all := s.refusals(t); len(all) != 1 {
		t.Errorf("entries of the refused request = %+v, want one", all)
	}

	if ending.keepsToken {
		return
	}

	if got := s.denied(t, audit.ServerScope, accesstoken.ActionAuthenticate); len(got) != 1 {
		t.Errorf("denied entries of the token = %+v, want one", got)
	}
}

// lastWrite is one change of a job while the body of its last write arrives.
type lastWrite struct {
	during func(*testing.T, gateEnv)
	write  lockedWrite
	passes bool
}

func (tc lastWrite) run(t *testing.T) {
	t.Helper()

	e := setupJobTokenStateGate(t)
	e.setApplyPhase(t, "job-1")

	if status, body := e.send(t, e.token, tc.write.lock(e)); status != http.StatusOK {
		t.Fatalf("lock = %d %s, want 200", status, body)
	}

	r := tc.write.write(e)
	req := httptest.NewRequestWithContext(t.Context(), r.method, r.path,
		newSlowBody(r.body, func() { tc.during(t, e) }))
	req.Header.Set("Authorization", "Bearer "+e.token)
	req.Header.Set("Content-Type", "application/vnd.api+json")

	rec := httptest.NewRecorder()
	e.f.server.Config.Handler.ServeHTTP(rec, req)

	if passes := rec.Code == tc.write.written; passes != tc.passes {
		t.Errorf("write = %d %s, want it to pass: %t", rec.Code, rec.Body, tc.passes)
	}

	if got := e.refusals(t); (len(got) == 1) == tc.passes || len(got) > 1 {
		t.Errorf("entries that are no success = %+v, want one for a refused write only", got)
	}
}

// TestLastWriteOfAJobThatCancelsDuringTheBody proves that the second check keeps the
// last state of a job. A cancel that comes while the job sends its state does not
// refuse the write, because a canceling job may still write under its lock. A job
// that ended may not.
func TestLastWriteOfAJobThatCancelsDuringTheBody(t *testing.T) {
	t.Parallel()

	cancelJob := func(t *testing.T, e gateEnv) { t.Helper(); e.cancelJob(t, 0) }
	endJob := func(t *testing.T, e gateEnv) {
		t.Helper()
		e.jobs.update(t, "job-1", func(j *job.Job) { j.State = job.StateFailed })
	}

	for _, w := range lockedWrites() {
		t.Run(w.name+"/cancel", func(t *testing.T) {
			t.Parallel()
			lastWrite{during: cancelJob, write: w, passes: true}.run(t)
		})
		t.Run(w.name+"/end", func(t *testing.T) {
			t.Parallel()
			lastWrite{during: endJob, write: w, passes: false}.run(t)
		})
	}
}

func hasWorkspace(t *testing.T, s recheckServer) bool {
	t.Helper()

	list, err := s.store.ListWorkspaces(t.Context(), "acme")
	if err != nil {
		t.Fatalf("list workspaces: %v", err)
	}

	return len(list) > 0
}

func hasState(t *testing.T, s recheckServer) bool {
	t.Helper()

	list, err := s.store.ListWorkspaces(t.Context(), "acme")
	if err != nil {
		t.Fatalf("list workspaces: %v", err)
	}

	for i := range list {
		_, total, err := s.store.ListStateVersions(t.Context(), list[i].ID, workspace.Page{Limit: 10, Offset: 0})
		if err != nil {
			t.Fatalf("list states: %v", err)
		}

		if total > 0 {
			return true
		}
	}

	return false
}

func hasStack(t *testing.T, s recheckServer) bool {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/stacks/acme/web/prod", http.NoBody)
	req.Header.Set("Authorization", "token "+adminToken)

	return s.do(req).Code == http.StatusOK
}

// blobKeys returns the keys of all blobs, one for each line.
func blobKeys(t *testing.T, blobs *fs.Store) string {
	t.Helper()

	page, err := blobs.ListPage(t.Context(), blob.PageRequest{Prefix: "", After: "", Limit: blob.MaxPageLimit})
	if err != nil {
		t.Fatalf("list blobs: %v", err)
	}

	keys := make([]string, 0, len(page.Objects))
	for i := range page.Objects {
		keys = append(keys, page.Objects[i].Key.String())
	}

	return strings.Join(keys, "\n")
}
