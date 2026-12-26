package server_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/castest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// casSubjectAttr is the subject attribute of the CAS provider of the tests.
const casSubjectAttr = "employeeNumber"

// casEnv is a provider environment with the stored CAS provider "campus" over
// a test CAS server.
type casEnv struct {
	providerEnv

	cas *castest.Server
}

// casPerson is the person who signs in at the CAS server. The CAS user is not
// the subject.
func casPerson() castest.Person {
	return castest.Person{
		AuthTime: time.Time{}, User: "alice",
		Attributes: map[string][]string{casSubjectAttr: {"0001"}},
	}
}

// newCASEnv starts a CAS server and creates its provider through the API.
func newCASEnv(t *testing.T) casEnv {
	t.Helper()

	e := newProviderEnv(t)
	e.casTrust.server = castest.New(t, castest.Config{Now: e.clock.Now, RedirectTo: "", SlowFor: 0})
	srv := e.casTrust.server

	body := `{"id":"campus","mode":"cas","cas":{"serverURL":"` + srv.URL() + `","subjectAttribute":"` +
		casSubjectAttr + `"}}`

	rec := e.adminDo(t, http.MethodPost, "/api/server/sign-in-providers", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create the CAS provider = %d %s, want 201", rec.Code, rec.Body.String())
	}

	return casEnv{providerEnv: e, cas: srv}
}

// begin starts a sign-in with the query and returns the sign-in cookie and
// the URL of the login page of the CAS server.
func (e casEnv) begin(t *testing.T, query string) (*http.Cookie, *url.URL) {
	t.Helper()

	rec := e.get(t, "/api/server/sign-in/campus"+query)

	login, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || err != nil || !strings.HasPrefix(login.String(), e.cas.URL()+"/login?") {
		t.Fatalf("start = %d to %q, want 302 to the CAS server: %s", rec.Code, rec.Header().Get("Location"),
			rec.Body.String())
	}

	return cookieOf(rec, apiserver.SignInCookie), login
}

// login signs p in at the CAS server and returns the query of the callback,
// with the ticket.
func (e casEnv) login(t *testing.T, login *url.URL, p castest.Person, a castest.Answer) url.Values {
	t.Helper()

	e.cas.SetLogin(p, a)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, login.String(), http.NoBody)
	if err != nil {
		t.Fatalf("login request: %v", err)
	}

	resp, err := e.cas.Client().Do(req)
	if err != nil {
		t.Fatalf("login request: %v", err)
	}

	ticket, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); err != nil || closeErr != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d, %v, %v; want a ticket", resp.StatusCode, err, closeErr)
	}

	back, err := url.Parse(login.Query().Get("service"))
	if err != nil {
		t.Fatalf("service URL: %v", err)
	}

	q := back.Query()
	q.Set("ticket", string(ticket))

	return q
}

// finish sends the callback q with the sign-in cookie.
func (e casEnv) finish(t *testing.T, q url.Values, binding *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()

	return e.get(t, "/api/server/sign-in/campus/callback?"+q.Encode(), binding)
}

// checkGenericRefusal fails unless rec is the generic 400 with no session.
func checkGenericRefusal(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	if rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), "sign-in failed: start the sign-in again") ||
		cookieOf(rec, apiserver.SessionCookie) != nil {
		t.Fatalf("callback = %d %s, want the generic 400 with no session", rec.Code, rec.Body.String())
	}
}

// TestCASCallbackRefusals sends callbacks of a CAS provider to the server. A
// valid ticket opens a session for the subject attribute. A callback with no
// ticket, with a used ticket, with an answer that has no subject attribute, and
// with an old login for a fresh sign-in opens none.
func TestCASCallbackRefusals(t *testing.T) {
	t.Parallel()

	t.Run("a valid ticket", func(t *testing.T) {
		t.Parallel()

		e := newCASEnv(t)
		binding, login := e.begin(t, "")

		rec := e.finish(t, e.login(t, login, casPerson(), castest.AnswerSuccess), binding)
		if rec.Code != http.StatusSeeOther || cookieOf(rec, apiserver.SessionCookie) == nil {
			t.Fatalf("callback = %d %s, want 303 with a session", rec.Code, rec.Body.String())
		}

		e.checkSource(t, "campus:0001", principal.SourceCAS)
	})

	t.Run("no ticket", func(t *testing.T) {
		t.Parallel()

		e := newCASEnv(t)
		binding, login := e.begin(t, "")
		q := e.login(t, login, casPerson(), castest.AnswerSuccess)
		q.Del("ticket")

		checkGenericRefusal(t, e.finish(t, q, binding))
		e.checkOneRefusal(t, "campus", "sign-in input is not valid")
	})

	t.Run("a used ticket", func(t *testing.T) {
		t.Parallel()

		e := newCASEnv(t)
		binding, login := e.begin(t, "")
		first := e.login(t, login, casPerson(), castest.AnswerSuccess)

		if rec := e.finish(t, first, binding); rec.Code != http.StatusSeeOther {
			t.Fatalf("first callback = %d, want 303", rec.Code)
		}

		// The second sign-in has its own state, so only the record of the
		// ticket refuses it.
		binding, login = e.begin(t, "")
		second := e.login(t, login, casPerson(), castest.AnswerSuccess)
		second.Set("ticket", first.Get("ticket"))
		before := e.cas.Validations()

		checkGenericRefusal(t, e.finish(t, second, binding))
		e.checkOneRefusal(t, "campus", "sign-in value was used before")

		if got := e.cas.Validations(); got != before {
			t.Fatalf("the used ticket went to the CAS server: %d validations, want %d", got, before)
		}
	})

	t.Run("no subject attribute", func(t *testing.T) {
		t.Parallel()

		e := newCASEnv(t)
		binding, login := e.begin(t, "")
		p := casPerson()
		p.Attributes = map[string][]string{"mail": {"alice@example.com"}}

		checkGenericRefusal(t, e.finish(t, e.login(t, login, p, castest.AnswerSuccess), binding))
		e.checkOneRefusal(t, "campus", "identity provider answer failed a check")
	})

	t.Run("an old login for a fresh sign-in", func(t *testing.T) {
		t.Parallel()

		e := newCASEnv(t)
		binding, login := e.begin(t, "?fresh=1")

		if login.Query().Get("renew") != "true" {
			t.Fatalf("login URL = %s, want renew=true", login)
		}

		checkGenericRefusal(t, e.finish(t, e.login(t, login, casPerson(), castest.AnswerNotFromNewLogin), binding))
		e.checkOneRefusal(t, "campus", "identity provider answer failed a check")
	})
}

// jsonField returns the JSON field name with the value "x".
func jsonField(name string) string { return `"` + name + `":"x"` }

// TestCASProviderRequests proves that the provider routes refuse a CAS
// provider that is not complete or that has a setting of another mode, store
// nothing for it, and show the settings of a valid one.
func TestCASProviderRequests(t *testing.T) {
	t.Parallel()

	const path = "/api/server/sign-in-providers"

	e := newProviderEnv(t)

	for name, body := range map[string]string{
		"no cas object":   `{"id":"campus","mode":"cas"}`,
		"no attribute":    `{"id":"campus","mode":"cas","cas":{"serverURL":"https://cas.example/cas"}}`,
		"empty attribute": `{"id":"campus","mode":"cas","cas":{"serverURL":"https://cas.example/cas","subjectAttribute":""}}`,
		"no server URL":   `{"id":"campus","mode":"cas","cas":{"subjectAttribute":"employeeNumber"}}`,
		"http server URL": `{"id":"campus","mode":"cas","cas":{"serverURL":"http://127.0.0.1/cas","subjectAttribute":"employeeNumber"}}`,
		"private server":  `{"id":"campus","mode":"cas","cas":{"serverURL":"https://10.0.0.5/cas","subjectAttribute":"a"}}`,
		"metadata server": `{"id":"campus","mode":"cas","cas":{"serverURL":"https://169.254.169.254/cas","subjectAttribute":"a"}}`,
		"localhost":       `{"id":"campus","mode":"cas","cas":{"serverURL":"https://localhost/cas","subjectAttribute":"a"}}`,
		"unknown field":   `{"id":"campus","mode":"cas","cas":{"serverURL":"https://cas.example/cas","subjectAttribute":"a","user":"b"}}`,
		"client secret":   `{"id":"campus","mode":"cas",` + jsonField("clientSecret") + `,"cas":{"serverURL":"https://cas.example/cas","subjectAttribute":"a"}}`,
		"client ID":       `{"id":"campus","mode":"cas","clientID":"x","cas":{"serverURL":"https://cas.example/cas","subjectAttribute":"a"}}`,
		"cas object of OIDC": `{"id":"campus","issuer":"https://idp.example","clientID":"x",` + jsonField("clientSecret") + `,` +
			`"cas":{"serverURL":"https://cas.example/cas","subjectAttribute":"a"}}`,
	} {
		if rec := e.adminDo(t, http.MethodPost, path, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: create = %d %s, want 400", name, rec.Code, rec.Body.String())
		}
	}

	if rec := e.adminDo(t, http.MethodGet, path+"/campus", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("read after the refused creates = %d, want 404", rec.Code)
	}

	const (
		values   = `"serverURL":"https://cas.example/cas","subjectAttribute":"employeeNumber"}`
		settings = `"cas":{"allowedRanges":[],` + values
	)

	rec := e.adminDo(t, http.MethodPost, path, `{"id":"campus","mode":"cas","cas":{`+values+`}`)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), settings) ||
		!strings.Contains(rec.Body.String(), `"clientSecretSet":false`) {
		t.Fatalf("create = %d %s, want 201 with the CAS settings and no client secret", rec.Code, rec.Body.String())
	}

	for name, change := range map[string]struct {
		body string
		want int
	}{
		"empty attribute":        {`{"version":1,"cas":{"subjectAttribute":""}}`, http.StatusBadRequest},
		"empty cas object":       {`{"version":1,"cas":{}}`, http.StatusBadRequest},
		"client secret":          {`{"version":1,` + jsonField("clientSecret") + `}`, http.StatusBadRequest},
		"another mode":           {`{"version":1,"mode":"oidc"}`, http.StatusBadRequest},
		"private server":         {`{"version":1,"cas":{"serverURL":"https://10.0.0.5/cas"}}`, http.StatusBadRequest},
		"another attribute":      {`{"version":1,"cas":{"subjectAttribute":"mail"}}`, http.StatusConflict},
		"another CAS server URL": {`{"version":1,"cas":{"serverURL":"https://evil.example/cas"}}`, http.StatusConflict},
	} {
		if rec := e.adminDo(t, http.MethodPatch, path+"/campus", change.body); rec.Code != change.want {
			t.Errorf("%s: change = %d %s, want %d", name, rec.Code, rec.Body.String(), change.want)
		}
	}

	if rec := e.adminDo(t, http.MethodGet, path+"/campus", ""); !strings.Contains(rec.Body.String(), settings) ||
		!strings.Contains(rec.Body.String(), `"version":1`) {
		t.Fatalf("read after the refused changes = %s, want the first settings", rec.Body.String())
	}
}

// startDenials returns the number of the denied audit entries of a sign-in
// through the provider campus that could not start.
func (e providerEnv) startDenials(t *testing.T) int {
	t.Helper()

	n := 0

	entries := e.serverEntries(t)
	for i := range entries {
		en := &entries[i]
		if en.Outcome == audit.OutcomeDenied && en.Action == session.ActionSignIn &&
			en.Subject == "sign-in:campus" && strings.Contains(en.Reason, "sign-in provider cannot start") {
			n++
		}
	}

	return n
}

// TestSignInProviderThatCannotStart proves that the start and the callback of a
// stored provider whose method the server cannot make answer 502, and that the
// refusal has one audit entry with the provider and the reason.
func TestSignInProviderThatCannotStart(t *testing.T) {
	t.Parallel()

	const body = `{"id":"campus","mode":"cas","cas":{"serverURL":"https://cas.example/cas",` +
		`"subjectAttribute":"employeeNumber"}}`

	for name, path := range map[string]string{
		"start": "/api/server/sign-in/campus", "callback": "/api/server/sign-in/campus/callback?state=x&ticket=ST-1",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// The environment has no CAS server, so the build of the method fails.
			e := newProviderEnv(t)

			rec := e.adminDo(t, http.MethodPost, "/api/server/sign-in-providers", body)
			if rec.Code != http.StatusCreated {
				t.Fatalf("create = %d %s, want 201", rec.Code, rec.Body.String())
			}

			rec = e.get(t, path)
			got := rec.Body.String()

			if rec.Code != http.StatusBadGateway || !strings.Contains(got, "identity provider is not available") ||
				strings.Contains(got, "no CAS server") {
				t.Fatalf("%s = %d %s, want 502 with no cause", name, rec.Code, got)
			}

			if n := e.startDenials(t); n != 1 {
				t.Fatalf("the audit log holds %d entries of the refusal, want 1", n)
			}
		})
	}
}
