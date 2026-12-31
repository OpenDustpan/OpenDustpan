package casauth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/casauth"
	"opendustpan.org/opendustpan/internal/castest"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

// The tests in this file send hostile input to one layer of the method
// each, as if every other layer had failed.

// Errors of the stubs of the tests.
var (
	errStoreDown   = errors.New("the store is down")
	errSettingsBad = errors.New("the settings cannot be read")
)

// alice is the person of the tests in this file.
func alice() sessiontest.TestPerson {
	return sessiontest.TestPerson{
		AuthTime: time.Time{}, Subject: "alice-0001", UserName: "alice", Name: "Alice Example",
		Email: "alice@example.com", Groups: nil, GroupsPresent: false, Disabled: false,
	}
}

// begin starts a sign-in of s and fails the test on an error.
func (s setup) begin(t *testing.T, fresh bool) session.Redirect {
	t.Helper()

	r, err := s.method.Begin(t.Context(), session.BeginInput{ProviderID: provider, State: "c3RhdGU", Fresh: fresh})
	if err != nil {
		t.Fatalf("Begin() = %v", err)
	}

	return r
}

// refused fails unless err is want and a is the zero Assertion.
func refused(t *testing.T, a session.Assertion, err, want error) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Fatalf("Finish() = %v, want %v", err, want)
	}

	if a.Subject != "" || a.ProviderID != "" || a.Method != "" || a.AuthTimeKnown || a.GroupsPresent {
		t.Fatalf("the Assertion of an error is %+v, want the zero value", a)
	}
}

// TestNewRefusesAConfigThatIsNotValid is layer 1 of the settings: New
// refuses each setting outside its allowlist, an http:// CAS URL among
// them.
func TestNewRefusesAConfigThatIsNotValid(t *testing.T) {
	t.Parallel()

	s := newSetup(t, options{resolve: netip.Addr{}, groups: false})

	cases := []struct {
		change func(c *casauth.Config)
		name   string
	}{
		{name: "an http CAS URL", change: func(c *casauth.Config) { c.ServerURL = "http://cas.example.com/cas" }},
		{name: "a CAS URL with a query", change: func(c *casauth.Config) { c.ServerURL += "?x=1" }},
		{name: "a CAS URL with user information", change: func(c *casauth.Config) {
			c.ServerURL = "https://u:p@cas.example.com/cas"
		}},
		{name: "a CAS URL with a fragment", change: func(c *casauth.Config) { c.ServerURL += "#f" }},
		{name: "a relative CAS URL", change: func(c *casauth.Config) { c.ServerURL = "/cas" }},
		{name: "a CAS URL of a private address", change: func(c *casauth.Config) {
			c.ServerURL, c.Rules = "https://10.0.0.1/cas", egress.Rules{Allow: nil, LoopbackForTests: false}
		}},
		{name: "a CAS URL of localhost", change: func(c *casauth.Config) {
			c.ServerURL, c.Rules = "https://localhost/cas", egress.Rules{Allow: nil, LoopbackForTests: false}
		}},
		{
			name:   "an http external URL",
			change: func(c *casauth.Config) { c.ExternalURL = "http://dustpan.example.com" },
		},
		{name: "an external URL with a query", change: func(c *casauth.Config) { c.ExternalURL += "?a=b" }},
		{name: "a provider ID that is not valid", change: func(c *casauth.Config) { c.ProviderID = "Corp/../x" }},
		{name: "a reserved provider ID", change: func(c *casauth.Config) { c.ProviderID = "housekeeping" }},
		{name: "an attribute with a space", change: func(c *casauth.Config) { c.SubjectAttribute = "a b" }},
		{name: "an attribute with markup", change: func(c *casauth.Config) { c.GroupsAttribute = "x><y" }},
		{name: "no ticket store", change: func(c *casauth.Config) { c.Tickets = nil }},
		{name: "no switch", change: func(c *casauth.Config) { c.Enabled = nil }},
		{name: "a negative timeout", change: func(c *casauth.Config) { c.Timeout = -time.Second }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := baseConfig(s.srv, s.tickets, s.off, s.now)
			tc.change(&cfg)

			if _, err := casauth.New(cfg); !errors.Is(err, casauth.ErrConfig) {
				t.Fatalf("New() = %v, want ErrConfig", err)
			}
		})
	}
}

// TestNewRefusesACASConfigWithoutASubjectAttribute sends a configuration with
// no subject attribute to New, and an answer with a CAS user but without the
// named attribute to Finish. The CAS user is never the subject: another person
// can get the user name later.
func TestNewRefusesACASConfigWithoutASubjectAttribute(t *testing.T) {
	t.Parallel()

	t.Run("a configuration with no subject attribute", func(t *testing.T) {
		t.Parallel()

		s := newSetup(t, options{resolve: netip.Addr{}, groups: false})

		cfg := baseConfig(s.srv, s.tickets, s.off, s.now)
		cfg.SubjectAttribute = ""

		if _, err := casauth.New(cfg); !errors.Is(err, casauth.ErrConfig) {
			t.Fatalf("New() = %v, want ErrConfig", err)
		}
	})

	for name, values := range map[string][]string{
		"no attribute": nil, "an empty attribute": {""}, "two values": {"alice-0001", "mallory-0002"},
	} {
		t.Run("an answer with "+name, func(t *testing.T) {
			t.Parallel()

			s := newSetup(t, options{resolve: netip.Addr{}, groups: false})
			r := s.begin(t, false)
			q := loginQuery(t, r)

			p := s.person(alice())
			delete(p.Attributes, subjectAttr)

			if values != nil {
				p.Attributes[subjectAttr] = values
			}

			ticket := s.srv.Issue(q.Get("service"), false, p, castest.AnswerSuccess)

			a, err := s.method.Finish(t.Context(), s.callback(t, r, q.Get("service"), ticket))
			refused(t, a, err, session.ErrMethodAnswer)
		})
	}
}

// TestFinishRefusesAHostileTicket is layer 1 of the callback: a ticket
// outside the allowlist never reaches the store or the CAS server.
func TestFinishRefusesAHostileTicket(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		ticket string
	}{
		{name: "257 characters", ticket: "ST-" + strings.Repeat("a", 254)},
		{name: "a percent sign", ticket: "ST-1-a%41"},
		{name: "a proxy ticket", ticket: "PT-1-abc"},
		{name: "a query", ticket: "ST-1&pgtUrl=https://evil.example.com"},
		{name: "a NUL byte", ticket: "ST-1-a\x00"},
		{name: "no prefix", ticket: "1-abc"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newSetup(t, options{resolve: netip.Addr{}, groups: false})
			cb := s.issue(t, s.begin(t, false), alice(), castest.AnswerSuccess)
			cb.Ticket = tc.ticket

			a, err := s.method.Finish(t.Context(), cb)
			refused(t, a, err, session.ErrMethodInput)

			if s.tickets.Calls() != 0 || s.srv.Validations() != 0 {
				t.Fatalf("store calls %d and validations %d, want 0 and 0", s.tickets.Calls(), s.srv.Validations())
			}
		})
	}

	if !casauth.ValidTicket("ST-" + strings.Repeat("a", 253)) {
		t.Fatal("a ticket of 256 characters is refused, want it valid")
	}
}

// TestFinishRefusesAHostileAnswer is layer 2 of the answer: the parser
// refuses each hostile form of the answer of the CAS server.
func TestFinishRefusesAHostileAnswer(t *testing.T) {
	t.Parallel()

	cases := []struct {
		want   error
		name   string
		answer castest.Answer
		fresh  bool
	}{
		{name: "a DTD", answer: castest.AnswerDTD, want: session.ErrMethodAnswer, fresh: false},
		{
			name:   "an entity expansion",
			answer: castest.AnswerEntityExpansion,
			want:   session.ErrMethodAnswer,
			fresh:  false,
		},
		{
			name:   "an answer deeper than the limit",
			answer: castest.AnswerDeep,
			want:   session.ErrMethodAnswer,
			fresh:  false,
		},
		{name: "an answer over 64 KiB", answer: castest.AnswerOversized, want: session.ErrMethodAnswer, fresh: false},
		{name: "a proxy ticket", answer: castest.AnswerProxy, want: session.ErrMethodAnswer, fresh: false},
		{name: "two users", answer: castest.AnswerTwoUsers, want: session.ErrMethodAnswer, fresh: false},
		{name: "not XML", answer: castest.AnswerBroken, want: session.ErrMethodAnswer, fresh: false},
		{name: "an empty answer", answer: castest.AnswerEmpty, want: session.ErrMethodAnswer, fresh: false},
		{
			name:   "an internal error",
			answer: castest.AnswerInternalError,
			want:   session.ErrMethodUnavailable,
			fresh:  false,
		},
		{
			name: "not from a new login in a fresh sign-in", answer: castest.AnswerNotFromNewLogin,
			want: session.ErrMethodAnswer, fresh: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newSetup(t, options{resolve: netip.Addr{}, groups: false})

			a, err := s.method.Finish(t.Context(), s.issue(t, s.begin(t, tc.fresh), alice(), tc.answer))
			refused(t, a, err, tc.want)
		})
	}
}

// TestFinishRefusesAServiceMismatch is layer 4 of the binding: a ticket
// that the CAS server issued for another service URL, or for the service
// URL of another state, does not validate.
func TestFinishRefusesAServiceMismatch(t *testing.T) {
	t.Parallel()

	cases := []struct {
		service func(s setup) string
		name    string
	}{
		{name: "another host", service: func(setup) string { return "https://evil.example.com/callback" }},
		{name: "another state", service: func(s setup) string { return s.method.ServiceURL("b3RoZXI") }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newSetup(t, options{resolve: netip.Addr{}, groups: false})
			r := s.begin(t, false)
			ticket := s.srv.Issue(tc.service(s), false, s.person(alice()), castest.AnswerSuccess)

			a, err := s.method.Finish(t.Context(), s.callback(t, r, loginQuery(t, r).Get("service"), ticket))
			refused(t, a, err, session.ErrMethodRejected)

			services := s.srv.Services()
			if len(services) != 1 || services[0] != s.method.ServiceURL("c3RhdGU") {
				t.Fatalf("validated services = %q, want the service URL of the method", services)
			}
		})
	}
}

// TestFinishErrorHoldsNoTicket proves that the error of a validation request that
// fails holds neither the ticket nor the state: for a server that is down and for
// one that is slow.
func TestFinishErrorHoldsNoTicket(t *testing.T) {
	t.Parallel()

	for name, answer := range map[string]castest.Answer{
		"the server is down": castest.AnswerSuccess, "the server is slow": castest.AnswerSlow,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newSetup(t, options{resolve: netip.Addr{}, groups: false})
			cb := s.issue(t, s.begin(t, false), alice(), answer)

			if answer != castest.AnswerSlow {
				s.srv.Close()
			}

			a, err := s.method.Finish(t.Context(), cb)
			refused(t, a, err, session.ErrMethodUnavailable)

			for _, secret := range []string{cb.Ticket, cb.State, "ticket=", "serviceValidate"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("the error %q holds %q", err, secret)
				}
			}
		})
	}
}

// TestFinishErrorHoldsNoUnknownCode proves that a failure code that the CAS
// protocol does not define never goes to the error, because a hostile CAS server
// can put the ticket in it.
func TestFinishErrorHoldsNoUnknownCode(t *testing.T) {
	t.Parallel()

	s := newSetup(t, options{resolve: netip.Addr{}, groups: false})
	cb := s.issue(t, s.begin(t, false), alice(), castest.AnswerUnknownCode)

	a, err := s.method.Finish(t.Context(), cb)
	refused(t, a, err, session.ErrMethodRejected)

	if !strings.Contains(err.Error(), "a code that the CAS protocol does not define") ||
		strings.Contains(err.Error(), castest.UnknownCode) {
		t.Errorf("Finish() = %v, want the fixed text and no code of the server", err)
	}
}

// TestParseErrorQuotesNoAnswer proves that the error of an answer that is not
// valid XML, or not a CAS response, quotes no text of the answer. A hostile CAS
// server can put the ticket there.
func TestParseErrorQuotesNoAnswer(t *testing.T) {
	t.Parallel()

	const ticket = "ST-the-ticket"

	for name, body := range map[string]string{
		"an entity":        "<a>&" + ticket + ";</a>",
		"the root element": "<" + ticket + "></" + ticket + ">",
		"the end tag":      "<a></" + ticket + ">",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := casauth.ParseResponse([]byte(body))
			if !errors.Is(err, casauth.ErrAnswer) || strings.Contains(err.Error(), ticket) {
				t.Fatalf("ParseResponse() = %v, want ErrAnswer with no text of the answer", err)
			}
		})
	}
}

// TestFinishRefusesASubjectWithOuterSpaces proves that the method refuses a
// subject that starts or ends with a space, and does not make it another
// subject.
func TestFinishRefusesASubjectWithOuterSpaces(t *testing.T) {
	t.Parallel()

	for _, subject := range []string{" alice-0001", "alice-0001 ", "\u00a0alice-0001", " "} {
		t.Run(subject, func(t *testing.T) {
			t.Parallel()

			s := newSetup(t, options{resolve: netip.Addr{}, groups: false})
			p := alice()
			p.Subject = subject

			a, err := s.method.Finish(t.Context(), s.issue(t, s.begin(t, false), p, castest.AnswerSuccess))
			refused(t, a, err, session.ErrMethodAnswer)
		})
	}
}

// TestFinishChecksValidationRenew checks the validation request itself.
// The login URL and the authentication time do not prove what Finish sent.
func TestFinishChecksValidationRenew(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		want  []string
		fresh bool
	}{
		{name: "fresh", want: []string{"true"}, fresh: true},
		{name: "ordinary", want: nil, fresh: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newSetup(t, options{resolve: netip.Addr{}, groups: false})
			r := s.begin(t, tc.fresh)

			if _, err := s.method.Finish(t.Context(), s.browse(t, r, alice())); err != nil {
				t.Fatalf("Finish() = %v", err)
			}

			if got := s.srv.Validations(); got != 1 {
				t.Fatalf("validation requests = %d, want 1", got)
			}

			if got := s.srv.ValidationRenew(); !slices.Equal(got, tc.want) {
				t.Fatalf("renew at validation = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestFinishSendsNoPGTURL is layer 3 of the request: the method never asks
// for a proxy-granting ticket.
func TestFinishSendsNoPGTURL(t *testing.T) {
	t.Parallel()

	s := newSetup(t, options{resolve: netip.Addr{}, groups: false})
	r := s.begin(t, true)

	if _, err := s.method.Finish(t.Context(), s.browse(t, r, alice())); err != nil {
		t.Fatalf("Finish() = %v", err)
	}

	if s.srv.Validations() != 1 || s.srv.PGTURLs() != 0 {
		t.Fatalf("validations %d with pgtUrl %d, want 1 and 0", s.srv.Validations(), s.srv.PGTURLs())
	}
}

// TestFinishSendsATicketOneTime proves that the method sends a ticket one time
// when the CAS server ends the connection with no answer, also after a sign-in
// that left an open connection. The HTTP client can send a GET again on a
// connection that it used before.
func TestFinishSendsATicketOneTime(t *testing.T) {
	t.Parallel()

	s := newSetup(t, options{resolve: netip.Addr{}, groups: false})

	r := s.begin(t, false)
	if _, err := s.method.Finish(t.Context(), s.issue(t, r, alice(), castest.AnswerSuccess)); err != nil {
		t.Fatalf("Finish() of the first sign-in = %v", err)
	}

	r = s.begin(t, false)
	a, err := s.method.Finish(t.Context(), s.issue(t, r, alice(), castest.AnswerHangUp))
	refused(t, a, err, session.ErrMethodUnavailable)

	if n := s.srv.Validations(); n != 2 {
		t.Fatalf("%d validations of two tickets, want 2", n)
	}
}

// TestFinishRefusesAReplay is layer 3 of the store: a ticket gives one
// sign-in, also when the CAS server would validate it again, and a store
// that cannot write refuses the sign-in.
func TestFinishRefusesAReplay(t *testing.T) {
	t.Parallel()

	s := newSetup(t, options{resolve: netip.Addr{}, groups: false})
	r := s.begin(t, false)
	ticket := s.srv.Issue(loginQuery(t, r).Get("service"), false, s.person(alice()), castest.AnswerSuccess)

	// The store holds the ticket already, as after a sign-in on another
	// instance. The CAS server still holds it as unused.
	if err := s.tickets.Use(t.Context(), provider, ticket, s.now().Add(time.Hour)); err != nil {
		t.Fatalf("Use() = %v", err)
	}

	a, err := s.method.Finish(t.Context(), s.callback(t, r, loginQuery(t, r).Get("service"), ticket))
	refused(t, a, err, session.ErrReplay)

	if n := s.srv.Validations(); n != 0 {
		t.Fatalf("%d validations of a replayed ticket, want 0", n)
	}

	s.tickets.Fail(errStoreDown)

	a, err = s.method.Finish(t.Context(), s.issue(t, r, alice(), castest.AnswerSuccess))
	refused(t, a, err, session.ErrMethodUnavailable)
}

// TestFinishRefusesARedirectToAPrivateAddress is layer 3 of the egress
// rules: the method follows no redirect of the CAS server, so a redirect
// to another address never opens a connection.
func TestFinishRefusesARedirectToAPrivateAddress(t *testing.T) {
	t.Parallel()

	var hits atomic.Int64

	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(target.Close)

	for _, location := range []string{target.URL + "/internal", "https://10.0.0.1/", "https://169.254.169.254/"} {
		start := time.Now().Truncate(time.Millisecond)
		now := func() time.Time { return start }
		srv := castest.New(t, castest.Config{Now: now, RedirectTo: location, SlowFor: 0})
		s := setup{
			srv: srv, method: nil, tickets: sessiontest.NewMemoryTickets(now), off: &atomic.Bool{}, now: now,
			opts: options{resolve: netip.Addr{}, groups: false},
		}

		m, err := casauth.New(baseConfig(srv, s.tickets, s.off, now))
		if err != nil {
			t.Fatalf("New() = %v", err)
		}

		t.Cleanup(m.Close)
		s.method = m

		a, err := m.Finish(t.Context(), s.issue(t, s.begin(t, false), alice(), castest.AnswerRedirect))
		refused(t, a, err, session.ErrMethodUnavailable)
	}

	if n := hits.Load(); n != 0 {
		t.Fatalf("the target of the redirect got %d requests, want 0", n)
	}
}

// TestFinishRefusesAPlainHTTPValidationURL is layer 2 of the request: a
// CAS URL that is not https, as if New had not refused it, sends no
// ticket.
func TestFinishRefusesAPlainHTTPValidationURL(t *testing.T) {
	t.Parallel()

	s := newSetup(t, options{resolve: netip.Addr{}, groups: false})
	r := s.begin(t, false)
	cb := s.issue(t, r, alice(), castest.AnswerSuccess)

	u, err := url.Parse(strings.Replace(s.srv.URL(), "https://", "http://", 1))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	casauth.SetServerURLForTest(s.method, u)

	a, err := s.method.Finish(t.Context(), cb)
	refused(t, a, err, session.ErrMethodUnavailable)

	if n := s.srv.Validations(); n != 0 {
		t.Fatalf("%d validations over plain HTTP, want 0", n)
	}
}

// TestFinishFailsClosed is layer 5: a switch that cannot be read refuses
// the sign-in.
func TestFinishFailsClosed(t *testing.T) {
	t.Parallel()

	s := newSetup(t, options{resolve: netip.Addr{}, groups: false})
	cfg := baseConfig(s.srv, s.tickets, s.off, s.now)
	cfg.Enabled = func(context.Context) (bool, error) { return false, errSettingsBad }

	m, err := casauth.New(cfg)
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	t.Cleanup(m.Close)

	_, err = m.Begin(t.Context(), session.BeginInput{ProviderID: provider, State: "c3RhdGU", Fresh: false})
	if !errors.Is(err, session.ErrMethodUnavailable) {
		t.Fatalf("Begin() = %v, want ErrMethodUnavailable", err)
	}

	a, err := m.Finish(t.Context(), s.issue(t, s.begin(t, false), alice(), castest.AnswerSuccess))
	refused(t, a, err, session.ErrMethodUnavailable)

	if n := s.srv.Validations(); n != 0 {
		t.Fatalf("%d validations, want 0", n)
	}
}

// TestServiceURL checks the form of the service URL: the callback of the
// provider under the external URL, with the state as its only parameter.
func TestServiceURL(t *testing.T) {
	t.Parallel()

	s := newSetup(t, options{resolve: netip.Addr{}, groups: false})

	cases := []struct {
		state string
		want  string
	}{
		{state: "c3RhdGU", want: externalURL + "/api/server/sign-in/corp/callback?state=c3RhdGU"},
		{state: "a&ticket=ST-1", want: externalURL + "/api/server/sign-in/corp/callback?state=a%26ticket%3DST-1"},
	}

	for _, tc := range cases {
		if got := s.method.ServiceURL(tc.state); got != tc.want {
			t.Errorf("ServiceURL(%q) = %q, want %q", tc.state, got, tc.want)
		}
	}
}
