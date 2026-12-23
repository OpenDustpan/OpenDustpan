package dustpan_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

const (
	glassID     = "prn-glass"
	glassReason = "the identity provider is down"
	signOutRow  = "POST /api/server/sign-out"
)

// errAuditDown is the error of an audit log that does not answer.
var errAuditDown = errors.New("audit log down")

// requestAuditStore is a SQLite store that counts the reads of a session by
// its secret and keeps the entries of the requests of break-glass sessions.
// While down is true, it refuses each entry of the scope @server.
type requestAuditStore struct {
	*sqlite.Store

	mu      sync.Mutex
	entries []audit.Entry
	lookups int
	down    bool
}

func (s *requestAuditStore) GetSessionByDigest(ctx context.Context, d session.Digest) (session.Match, error) {
	s.mu.Lock()
	s.lookups++
	s.mu.Unlock()

	m, err := s.Store.GetSessionByDigest(ctx, d)
	if err != nil {
		return m, fmt.Errorf("get session: %w", err)
	}

	return m, nil
}

func (s *requestAuditStore) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	s.mu.Lock()
	down := s.down

	if !down && e.Action == session.ActionBreakGlassRequest {
		s.entries = append(s.entries, e)
	}
	s.mu.Unlock()

	if down {
		return audit.Entry{}, errAuditDown
	}

	stored, err := s.Store.AppendServer(ctx, e)
	if err != nil {
		return stored, fmt.Errorf("append: %w", err)
	}

	return stored, nil
}

// reset forgets the counts and sets down.
func (s *requestAuditStore) reset(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.entries, s.lookups, s.down = nil, 0, down
}

func (s *requestAuditStore) seen() ([]audit.Entry, int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.entries), s.lookups
}

// glassEntry is the entry of a write that the test makes in the store.
func glassEntry(at time.Time, object string) audit.Entry {
	return audit.Entry{
		At: at, Namespace: audit.ServerScope, Subject: "admin", IDPSubject: "", TokenID: "", Action: "test",
		Object: object, Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1",
		UserAgent: "test", Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, Reason: "",
		PrincipalKind: "", JobID: "", Origin: nil,
	}
}

// glassNow is the clock of the server and of the sessions of a glassFixture.
func glassNow() time.Time { return time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC) }

// glassFixture is a server with every module over a requestAuditStore, with
// one break-glass person.
type glassFixture struct {
	srv   *dustpan.Server
	store *requestAuditStore
	next  int
}

func newGlassFixture(t *testing.T) *glassFixture {
	t.Helper()

	p := newPorts(t)
	st := &requestAuditStore{Store: p.st, mu: sync.Mutex{}, entries: nil, lookups: 0, down: false}
	srv := newModuleServerOn(t, p, dustpan.WithLDAPProvider(describedLDAPProvider()), dustpan.WithNamespaceStore(st),
		dustpan.WithClock(glassNow),
		dustpan.WithSettings(p.st.SettingStore(), cli.SettingDeclarations(), nil))
	now := glassNow()

	err := p.st.CreatePrincipal(t.Context(), principal.Principal{
		CreatedAt: now, UpdatedAt: now, DisabledAt: time.Time{}, ID: glassID, Subject: "break-glass:ana",
		DisplayName: "Ana", Kind: principal.KindPerson, Source: principal.SourceOIDC, Namespace: "", GroupCount: 0,
		BreakGlass: true,
	}, glassEntry(now, principal.Ref(glassID)))
	if err != nil {
		t.Fatalf("create the break-glass person: %v", err)
	}

	return &glassFixture{srv: srv, store: st, next: 0}
}

// session stores a new session of the break-glass person with reason.
func (f *glassFixture) session(t *testing.T, reason string) session.Secret {
	t.Helper()

	key, err := session.NewSecret()
	if err != nil {
		t.Fatalf("secret: %v", err)
	}

	f.next++
	id := "ses-" + strconv.Itoa(f.next)
	now := glassNow()

	err = f.store.CreateSession(t.Context(), session.Session{
		CreatedAt: now, LastSeenAt: now, AuthTime: now, EndedAt: time.Time{}, ID: id, PrincipalID: glassID,
		Provider: session.LocalProviderID, EndReason: "", SignInReason: reason, SourceIP: "192.0.2.1",
		UserAgent: "test", Generation: 1,
	}, session.DigestOf(key), glassEntry(now, id))
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	return key
}

// send sends one request to the route pattern with the session cookie of key,
// as the console sends it.
func (f *glassFixture) send(t *testing.T, pattern string, key session.Secret) *httptest.ResponseRecorder {
	t.Helper()

	method, path, _ := strings.Cut(pattern, " ")
	req := httptest.NewRequestWithContext(
		t.Context(), method, wildcardPattern.ReplaceAllString(path, "zz"), http.NoBody,
	)
	req.AddCookie(&http.Cookie{
		Name: sessionauth.Cookie, Value: key.Reveal(), Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	req.Header.Set("Origin", "https://dustpan.example")
	req.Header.Set(sessionauth.CSRFHeader, session.CSRFValue(key))

	rec := httptest.NewRecorder()
	f.srv.UngatedHandler().ServeHTTP(rec, req)

	return rec
}

// patternsByAdapter returns the patterns with a method that each adapter lists.
func patternsByAdapter(srv *dustpan.Server) map[string][]string {
	out := map[string][]string{}

	for _, source := range srv.RouteSources() {
		for _, pattern := range source.Patterns {
			if method, _, found := strings.Cut(pattern, " "); found && method != "" {
				out[source.Name] = append(out[source.Name], pattern)
			}
		}
	}

	return out
}

// noSessionAdapters names the adapters that take no session cookie on any
// route, with the reason. An adapter that is not here must serve at least one
// route to a session.
//
//nolint:gochecknoglobals // A fixed table; Go has no constant maps.
var noSessionAdapters = map[string]string{
	"runners":        "the runner protocol takes join tokens, runner keys and job tokens",
	"githostwebhook": "the signature of the delivery is the credential",
	"tofuhttp":       "the state backend takes a token as the password of basic authentication",
}

// TestEveryRouteRecordsBreakGlassRequests sends a request of a break-glass
// session to each route of each adapter through the served handler. Each request
// that reads a session leaves exactly one entry, with the route, the session and
// the reason. With an audit log that does not answer, each such request answers
// 503 with the code of the refusal. Only the sign-out needs no entry.
func TestEveryRouteRecordsBreakGlassRequests(t *testing.T) {
	t.Parallel()

	f := newGlassFixture(t)
	covered := map[string]int{}

	for adapter, patterns := range patternsByAdapter(f.srv) {
		for _, pattern := range patterns {
			if pattern == signOutRow {
				checkSignOut(t, f)
			} else if f.checkRoute(t, pattern) {
				covered[adapter]++
			}
		}
	}

	checkCoverage(t, f.srv, covered)
}

// checkRoute sends a request of a new session to the route pattern, with a
// working audit log and then with one that does not answer. It returns false
// when the route reads no session.
func (f *glassFixture) checkRoute(t *testing.T, pattern string) bool {
	t.Helper()

	key := f.session(t, glassReason)
	object := session.FullRef(glassID, "ses-"+strconv.Itoa(f.next))

	f.store.reset(false)

	rec := f.send(t, pattern, key)
	entries, lookups := f.store.seen()

	if lookups == 0 {
		if len(entries) != 0 {
			t.Errorf("%s: %d entries for a request that read no session", pattern, len(entries))
		}

		return false
	}

	if len(entries) != 1 {
		t.Errorf("%s: %d entries (status %d), want 1", pattern, len(entries), rec.Code)

		return true
	}

	if e := entries[0]; e.Outcome != audit.OutcomeSuccess || e.Reason != glassReason || e.Object != object ||
		changeValue(&e, session.ChangeRoute) != pattern {
		t.Errorf("%s: entry = %+v, want the route, the reason and the object %s", pattern, e, object)
	}

	f.store.reset(true)
	checkUnrecordedAnswer(t, pattern, f.send(t, pattern, key))
	f.store.reset(false)

	return true
}

// checkUnrecordedAnswer checks the answer rec of the route pattern to a request
// whose entry was not written.
func checkUnrecordedAnswer(t *testing.T, pattern string, rec *httptest.ResponseRecorder) {
	t.Helper()

	body := rec.Body.String()
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, errcode.BreakGlassRequestUnrecorded) ||
		rec.Header().Get("Retry-After") == "" || strings.Contains(body, errAuditDown.Error()) {
		t.Errorf("%s: audit log down: status %d, body %s, want 503 with the code %s and Retry-After",
			pattern, rec.Code, body, errcode.BreakGlassRequestUnrecorded)
	}
}

// checkCoverage checks that each adapter served at least one route to a
// session, except the adapters that take none.
func checkCoverage(t *testing.T, srv *dustpan.Server, covered map[string]int) {
	t.Helper()

	for _, adapter := range slices.Sorted(maps.Keys(patternsByAdapter(srv))) {
		reason, none := noSessionAdapters[adapter]

		switch {
		case none && covered[adapter] > 0:
			t.Errorf("adapter %s took a session on %d routes, and the list says: %s", adapter, covered[adapter], reason)
		case !none && covered[adapter] == 0:
			t.Errorf("adapter %s took a session on no route: the test proves nothing for it", adapter)
		default:
			t.Logf("adapter %s: %d routes take a session", adapter, covered[adapter])
		}
	}
}

// checkSignOut checks that a sign-out writes its own entry with the reason and no
// entry of the request, and that it works while the audit log refuses the
// entries of the requests, and with no stored reason.
func checkSignOut(t *testing.T, f *glassFixture) {
	t.Helper()

	key := f.session(t, glassReason)
	f.store.reset(false)

	rec := f.send(t, signOutRow, key)

	if entries, _ := f.store.seen(); rec.Code >= http.StatusMultipleChoices || len(entries) != 0 {
		t.Errorf("sign-out = %d with %d entries, want a success and no entry of the request", rec.Code, len(entries))
	}

	last, ok, err := f.store.LastEntry(t.Context(), audit.ServerScope)
	if err != nil || !ok || last.Action != session.ActionSignOut || last.Reason != glassReason {
		t.Errorf("entry of the sign-out = %+v, %t, %v, want one with the reason of the sign-in", last, ok, err)
	}

	for name, reason := range map[string]string{"audit log down": glassReason, "no stored reason": ""} {
		key = f.session(t, reason)
		f.store.reset(true)

		if rec = f.send(t, signOutRow, key); rec.Code >= http.StatusMultipleChoices {
			t.Errorf("sign-out, %s: status %d, body %s, want a success", name, rec.Code, rec.Body.String())
		}

		f.store.reset(false)

		if rec = f.send(t, "GET /api/server/session", key); rec.Code != http.StatusUnauthorized {
			t.Errorf("sign-out, %s: the ended session answers %d, want 401", name, rec.Code)
		}
	}
}

// TestBreakGlassSessionWithNoReason checks through the served handler that a
// session with no stored reason gets 401, and that the refused requests leave
// one denied entry and a count, not one entry each.
func TestBreakGlassSessionWithNoReason(t *testing.T) {
	t.Parallel()

	f := newGlassFixture(t)
	key := f.session(t, "")

	f.store.reset(false)

	const requests = 20

	for range requests {
		if rec := f.send(t, "GET /api/server/session", key); rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	}

	entries, _ := f.store.seen()
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied ||
		changeValue(&entries[0], "cause") != "no sign-in reason" {
		t.Fatalf("entries = %+v, want one denied entry for %d requests", entries, requests)
	}
}

func changeValue(e *audit.Entry, key string) string {
	for _, c := range e.Changes {
		if c.Key == key {
			return c.New
		}
	}

	return ""
}
