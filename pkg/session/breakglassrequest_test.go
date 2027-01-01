package session_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
)

// signInReason is the reason of the break-glass sign-ins of the tests.
const signInReason = "the identity provider is down"

const sessionRoute = "GET /api/server/session"

// errAuditDown is the error of a recorder whose audit log does not answer. Its
// text stands for the text of a driver.
var errAuditDown = errors.New("audit down: driver text")

// requestLog keeps the entries of the requests.
type requestLog struct {
	mu       sync.Mutex
	err      error
	recorded []audit.Entry
	refused  []audit.Entry
	noName   int
}

func (l *requestLog) record(_ context.Context, e audit.Entry) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.err != nil {
		return l.err
	}

	l.recorded = append(l.recorded, e)

	return nil
}

func (l *requestLog) refuse(_ context.Context, e audit.Entry) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.refused = append(l.refused, e)
}

// unnamed counts the requests that were refused because they have no name.
func (l *requestLog) unnamed(context.Context) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.noName++
}

func (l *requestLog) fail(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.err = err
}

// accepted returns the entries of the accepted requests.
func (l *requestLog) accepted() []audit.Entry {
	l.mu.Lock()
	defer l.mu.Unlock()

	return slices.Clone(l.recorded)
}

// denied returns the entries of the refused requests.
func (l *requestLog) denied() []audit.Entry {
	l.mu.Lock()
	defer l.mu.Unlock()

	return slices.Clone(l.refused)
}

// requestEntry returns the facts of one request.
func requestEntry() audit.Entry { return requestOf(http.MethodGet, sessionRoute) }

// requestOf returns the facts of a request with method to route.
func requestOf(method, route string) audit.Entry {
	e := signInEntry()
	e.Changes = []audit.Change{
		{Key: session.ChangeMethod, Old: nil, New: method, Layer: "", TakesEffect: ""},
		{Key: session.ChangeRoute, Old: nil, New: route, Layer: "", TakesEffect: ""},
	}

	return e
}

func changeOf(e *audit.Entry, key string) string {
	for _, c := range e.Changes {
		if c.Key == key {
			return c.New
		}
	}

	return ""
}

// startGlass starts a break-glass session with reason and returns it.
func (f sessionsFixture) startGlass(t *testing.T, reason string) (session.Session, session.Secret) {
	t.Helper()

	in := startInput(f.clock.Now())
	in.PrincipalID, in.Reason = breakGlassID, reason

	sess, secret, err := f.svc.Start(t.Context(), signInEntry(), in)
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	return sess, secret
}

// TestBreakGlassRequestIsRecorded checks that each request of a break-glass
// session gives one entry with the session, the reason and the request, and
// that a request of another person gives none.
func TestBreakGlassRequestIsRecorded(t *testing.T) {
	t.Parallel()

	f := newSessionsFixture(t)
	f.addBreakGlass(t)

	sess, glass := f.startGlass(t, signInReason)
	normal := f.startFor(t, personID)

	for range 3 {
		m, err := f.svc.Authenticate(t.Context(), glass, requestEntry())
		if err != nil || !m.RequestRecorded {
			t.Fatalf("Authenticate() = recorded %t, %v, want a recorded request", m.RequestRecorded, err)
		}
	}

	if m, err := f.svc.Authenticate(t.Context(), normal, requestEntry()); err != nil || m.RequestRecorded {
		t.Fatalf("a normal session: recorded %t, %v, want no entry", m.RequestRecorded, err)
	}

	recorded, refused := f.requests.accepted(), f.requests.denied()
	if len(recorded) != 3 || len(refused) != 0 {
		t.Fatalf("entries = %d recorded, %d refused, want 3 and 0", len(recorded), len(refused))
	}

	want := requestEntry()
	want.At, want.Namespace, want.Kind, want.Outcome = f.clock.Now(), audit.ServerScope, audit.KindChange,
		audit.OutcomeSuccess
	want.Action, want.Object = session.ActionBreakGlassRequest, session.FullRef(breakGlassID, sess.ID)
	want.Subject, want.PrincipalKind, want.Reason = "break-glass:ana", audit.PrincipalKindPerson, signInReason

	if !reflect.DeepEqual(recorded[0], want) {
		t.Fatalf("entry = %+v, want %+v", recorded[0], want)
	}

	if err := recorded[0].Validate(); err != nil {
		t.Fatalf("the audit log refuses the entry: %v", err)
	}
}

// TestBreakGlassRequestHostile sends each request that must not act straight
// to the service. The request gets no session, and the use of the session is
// not recorded, so nothing changed.
func TestBreakGlassRequestHostile(t *testing.T) {
	t.Parallel()

	good := requestEntry()

	noFacts, extra := signInEntry(), requestEntry()
	extra.Changes = append(extra.Changes, audit.Change{Key: "x", Old: nil, New: "y", Layer: "", TakesEffect: ""})

	cases := map[string]struct {
		want   error
		reason string
		entry  audit.Entry
		// down makes the audit write fail.
		down bool
		// refused is the count of the denied entries.
		refused int
	}{
		"the audit write fails": {session.ErrRequestUnrecorded, signInReason, good, true, 0},
		"no method and route":   {session.ErrRequestUnrecorded, signInReason, noFacts, false, 0},
		"a third change":        {session.ErrRequestUnrecorded, signInReason, extra, false, 0},
		"an empty method":       {session.ErrRequestUnrecorded, signInReason, requestOf("", sessionRoute), false, 0},
		"an empty route":        {session.ErrRequestUnrecorded, signInReason, requestOf("GET", ""), false, 0},
		"a long method": {
			session.ErrRequestUnrecorded, signInReason, requestOf(strings.Repeat("G", 33), sessionRoute), false, 0,
		},
		"a long route": {
			session.ErrRequestUnrecorded, signInReason, requestOf("GET", strings.Repeat("r", 513)), false, 0,
		},
		"a method with CR LF": {
			session.ErrRequestUnrecorded, signInReason, requestOf("GET\r\nX", sessionRoute), false, 0,
		},
		"a route with a line separator": {
			session.ErrRequestUnrecorded, signInReason, requestOf("GET", "GET /\u2028"), false, 0,
		},
		"a route that is not UTF-8": {
			session.ErrRequestUnrecorded, signInReason, requestOf("GET", "GET /\xff"), false, 0,
		},
		"no stored reason":          {session.ErrUnauthenticated, "", good, false, 1},
		"a stored reason of spaces": {session.ErrUnauthenticated, "   ", good, false, 1},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newSessionsFixture(t)
			f.addBreakGlass(t)

			sess, secret := f.startGlass(t, tc.reason)
			f.clock.Add(2 * session.TouchEvery)

			if tc.down {
				f.requests.fail(errAuditDown)
			}

			m, err := f.svc.Authenticate(t.Context(), secret, tc.entry)
			if !errors.Is(err, tc.want) || m.Session.ID != "" {
				t.Fatalf("Authenticate() = session %q, %v, want no session and %v", m.Session.ID, err, tc.want)
			}

			checkUnrecorded(t, err)

			if got := f.lastSeen(t, sess.ID); !got.Equal(sess.LastSeenAt) {
				t.Fatalf("last use = %s, want %s: a refused request changes nothing", got, sess.LastSeenAt)
			}

			f.requests.checkRefused(t, tc.refused, "no sign-in reason")

			unnamed := 0
			if errors.Is(tc.want, session.ErrRequestUnrecorded) && !tc.down {
				unnamed = 1
			}

			f.requests.checkUnnamed(t, unnamed)
		})
	}
}

// checkUnrecorded checks that an error of a request with no entry says that the
// server is unavailable and holds no text of the store.
func checkUnrecorded(t *testing.T, err error) {
	t.Helper()

	if errors.Is(err, session.ErrRequestUnrecorded) &&
		(!errors.Is(err, namespace.ErrUnavailable) || strings.Contains(err.Error(), "driver text")) {
		t.Fatalf("err = %v, want an unavailable error with no text of the store", err)
	}
}

// checkUnnamed checks that l holds want requests that were refused for their name.
func (l *requestLog) checkUnnamed(t *testing.T, want int) {
	t.Helper()

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.noName != want {
		t.Fatalf("requests with no name = %d, want %d", l.noName, want)
	}
}

// checkRefused checks that l holds no accepted request and n denied entries with
// cause.
func (l *requestLog) checkRefused(t *testing.T, n int, cause string) {
	t.Helper()

	recorded, refused := l.accepted(), l.denied()
	if len(recorded) != 0 || len(refused) != n {
		t.Fatalf("entries = %d recorded, %d refused, want 0 and %d", len(recorded), len(refused), n)
	}

	for i := range refused {
		if refused[i].Outcome != audit.OutcomeDenied || changeOf(&refused[i], "cause") != cause ||
			refused[i].Validate() != nil {
			t.Fatalf("refused entry = %+v, want a denied entry with the cause %q", refused[i], cause)
		}
	}
}

// TestBreakGlassReasonHostile sends a stored reason of a restored row straight
// to the check at the point of use.
func TestBreakGlassReasonHostile(t *testing.T) {
	t.Parallel()

	for name, reason := range map[string]string{
		"empty": "", "spaces": "  ", "CR LF": "a\r\nb", "tab": "a\tb", "DEL": "a\x7f", "line separator": "a\u2028b",
		"501 characters": strings.Repeat("a", 501), "not UTF-8": "\xff",
	} {
		var sess session.Session

		sess.SignInReason = reason

		if got, ok := sess.BreakGlassReason(); ok || got != "" {
			t.Errorf("%s: BreakGlassReason() = %q, %t, want none", name, got, ok)
		}
	}
}

// TestBreakGlassSignOutIsExempt checks that the sign-out passes with a failed
// audit write and with no stored reason, so that a person can always end a
// session, and that it does not mark the request as recorded.
func TestBreakGlassSignOutIsExempt(t *testing.T) {
	t.Parallel()

	for name, reason := range map[string]string{"the audit write fails": signInReason, "no stored reason": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newSessionsFixture(t)
			f.addBreakGlass(t)

			sess, secret := f.startGlass(t, reason)
			f.requests.fail(errAuditDown)

			m, err := f.svc.AuthenticateSignOut(t.Context(), secret, requestEntry())
			if err != nil || m.RequestRecorded {
				t.Fatalf("Authenticate() = recorded %t, %v, want a pass with no entry", m.RequestRecorded, err)
			}

			if err = f.svc.SignOut(t.Context(), signInEntry(), breakGlassID, sess.ID); err != nil {
				t.Fatalf("SignOut() = %v", err)
			}

			_, err = f.svc.AuthenticateSignOut(t.Context(), secret, requestEntry())
			if !errors.Is(err, session.ErrUnauthenticated) {
				t.Fatalf("after the sign-out: err = %v, want ErrUnauthenticated", err)
			}
		})
	}
}

// TestBreakGlassSecondCheckWritesNoEntry checks that the second check of a request
// applies the rules of the first one and writes no entry: the first check wrote the
// entry of the request, and the caller writes the entry of a refusal.
func TestBreakGlassSecondCheckWritesNoEntry(t *testing.T) {
	t.Parallel()

	f := newSessionsFixture(t)
	f.addBreakGlass(t)

	sess, secret := f.startGlass(t, signInReason)
	_, unreasoned := f.startGlass(t, "")

	if m, err := f.svc.AuthenticateAgain(t.Context(), secret); err != nil || m.Session.ID != sess.ID {
		t.Fatalf("good session: %q, %v, want a pass", m.Session.ID, err)
	}

	if err := f.svc.SignOut(t.Context(), signInEntry(), breakGlassID, sess.ID); err != nil {
		t.Fatalf("SignOut() = %v", err)
	}

	for name, s := range map[string]session.Secret{"ended": secret, "no reason": unreasoned} {
		if _, err := f.svc.AuthenticateAgain(t.Context(), s); !errors.Is(err, session.ErrUnauthenticated) {
			t.Errorf("%s: err = %v, want ErrUnauthenticated", name, err)
		}
	}

	f.requests.checkRefused(t, 0, "")
	f.requests.checkUnnamed(t, 0)
}

// TestBreakGlassRefusedRequestIsRecorded checks that a request of a break-glass
// session past its limit, and of an ended one, leaves a denied entry, that only
// the first says that time ended it, and that a refused session of another
// person leaves none.
func TestBreakGlassRefusedRequestIsRecorded(t *testing.T) {
	t.Parallel()

	f := newSessionsFixture(t)
	f.addBreakGlass(t)

	_, expired := f.startGlass(t, signInReason)
	f.clock.Add(session.DefaultBreakGlassMaxLength)

	ended, endedSecret := f.startGlass(t, signInReason)
	if err := f.svc.SignOut(t.Context(), signInEntry(), breakGlassID, ended.ID); err != nil {
		t.Fatalf("SignOut() = %v", err)
	}

	normal, normalSecret := f.start(t)
	if err := f.svc.SignOut(t.Context(), signInEntry(), personID, normal.ID); err != nil {
		t.Fatalf("SignOut() = %v", err)
	}

	for i, secret := range []session.Secret{expired, endedSecret, normalSecret} {
		_, err := f.svc.Authenticate(t.Context(), secret, requestEntry())
		if !errors.Is(err, session.ErrUnauthenticated) {
			t.Fatalf("err = %v, want ErrUnauthenticated", err)
		}

		// Only the first session ended by time alone.
		if _, byTime := errors.AsType[session.EndedByTimeError](err); byTime != (i == 0) {
			t.Errorf("session %d: ended by time = %t, want %t", i, byTime, i == 0)
		}
	}

	recorded, refused := f.requests.accepted(), f.requests.denied()
	if len(recorded) != 0 || len(refused) != 2 {
		t.Fatalf("entries = %d recorded, %d refused, want 0 and 2", len(recorded), len(refused))
	}

	for i, cause := range []string{"session expired", "session ended"} {
		if e := refused[i]; e.Outcome != audit.OutcomeDenied || e.Reason != signInReason ||
			changeOf(&e, "cause") != cause {
			t.Errorf("entry %d = %+v, want a denied entry with the cause %q", i, e, cause)
		}
	}
}

// TestBreakGlassRefusedRequestWithNoName checks that a refused request whose entry
// has no valid method and route leaves a log line and no entry.
func TestBreakGlassRefusedRequestWithNoName(t *testing.T) {
	t.Parallel()

	f := newSessionsFixture(t)
	f.addBreakGlass(t)

	_, secret := f.startGlass(t, signInReason)
	f.clock.Add(session.DefaultBreakGlassMaxLength)

	_, err := f.svc.Authenticate(t.Context(), secret, requestOf("GET\r\nX", sessionRoute))
	if !errors.Is(err, session.ErrUnauthenticated) {
		t.Fatalf("Authenticate() = %v, want ErrUnauthenticated", err)
	}

	f.requests.checkRefused(t, 0, "")
	f.requests.checkUnnamed(t, 1)
}

// TestBreakGlassRequestNeedsARecorder checks that a service with no recorder
// refuses a break-glass session and serves another person, and that the setter
// refuses a recorder with a missing function.
func TestBreakGlassRequestNeedsARecorder(t *testing.T) {
	t.Parallel()

	f := newSessionsFixture(t)
	f.addBreakGlass(t)

	svc, err := session.NewSessions(session.SessionsConfig{
		Store: f.store, Providers: nil, Inactivity: nil, Now: f.clock.Now,
	})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	_, glass := f.startGlass(t, signInReason)
	_, normal := f.start(t)

	if _, err := svc.Authenticate(t.Context(), glass, requestEntry()); !errors.Is(err, session.ErrRequestUnrecorded) {
		t.Errorf("break-glass session: err = %v, want ErrRequestUnrecorded", err)
	}

	if _, err := svc.Authenticate(t.Context(), normal, requestEntry()); err != nil {
		t.Errorf("another person: err = %v, want nil", err)
	}

	l := f.requests
	if svc.SetRequestRecorder(nil, l.refuse, l.unnamed) == nil ||
		svc.SetRequestRecorder(
			l.record,
			nil,
			l.unnamed,
		) == nil || svc.SetRequestRecorder(l.record, l.refuse, nil) == nil {
		t.Error("SetRequestRecorder() with a missing function = nil, want an error")
	}
}
