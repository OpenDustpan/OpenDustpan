package dustpan_test

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

const (
	// waitingDestroyJob is the ID of the job that waitingJobStore answers.
	waitingDestroyJob = "job-destroy"
	// staleSignInAge is older than each fresh-authentication window.
	staleSignInAge = 2 * time.Hour
	// maintenanceEnter stops each later sign-in, so the sweep leaves it out. It
	// asks for no fresh step.
	maintenanceEnter     = "POST /api/dustpan/v1/maintenance/enter"
	approvalsPattern     = "POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/approvals"
	confirmationsPattern = "POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/confirmations"
)

// waitingJobStore is a job store that also answers one destroy job, which
// waits for the approval of a person.
type waitingJobStore struct {
	*jobstore.Store

	waiting *job.Job
}

func (s waitingJobStore) Get(ctx context.Context, id job.ID) (job.Job, error) {
	if id == s.waiting.ID {
		return *s.waiting, nil
	}

	return s.Store.Get(ctx, id)
}

// waitingDestroy returns a destroy job that waits for one approval and for the
// confirmation of its requester, the person of the console session. It has no
// unit yet.
func waitingDestroy() *job.Job {
	var (
		j                      job.Job
		phase                  job.Phase
		approval, confirmation job.Gate
	)

	approval.Type, approval.Approvals = job.GateApproval, 1
	confirmation.Type, confirmation.Approvals = job.GateConfirmation, 1
	phase.Kind, phase.Gates = job.PhaseApply, []job.Gate{approval, confirmation}
	j.ID, j.State, j.Version = waitingDestroyJob, job.StateAwaitingApproval, 1
	j.StartedBy, j.StartedByID = consoleSubject, consolePerson
	j.Spec.Operation, j.Spec.Executor = job.OperationDestroy, job.ExecutorRunner
	j.Phases = []job.Phase{phase}

	return &j
}

// staleServer is a server with every module that asks for a fresh step. It
// holds the namespace acme with one workspace, one state and one profile.
type staleServer struct {
	handler  http.Handler
	sessions *session.Sessions
	store    *sqlite.Store
	// values are the values of the wildcards of the paths.
	values   map[string]string
	patterns []string
}

func newStaleServer(t *testing.T, extra ...dustpan.Option) staleServer {
	t.Helper()

	p := newPorts(t)
	seedConsoleAdmin(t, p.st)

	jobs, ok := p.st.Jobs().(*jobstore.Store)
	if !ok {
		t.Fatalf("the job store has the type %T", p.st.Jobs())
	}

	waiting := waitingDestroy()

	opts := append(fullServerOptions(t, p.st, p.blobs, p.authn), moduleOptions(t, p.st)...)
	opts = append(opts, signInOptions(t, p.st)...)
	opts = append(opts,
		dustpan.WithLDAPProvider(describedLDAPProvider()),
		dustpan.WithJobStore(waitingJobStore{Store: jobs, waiting: waiting}),
		dustpan.WithSettings(p.st.SettingStore(), access.SettingDeclarations(),
			settingtest.StaticMap{setting.SettingFreshAuthEnabled: settingtest.File("true")}),
	)
	opts = append(opts, extra...)

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	sessions, err := session.NewSessions(
		session.SessionsConfig{Store: p.st, Providers: nil, Inactivity: nil, Now: nil},
	)
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	s := staleServer{
		handler: srv.UngatedHandler(), sessions: sessions, store: p.st, patterns: privatePatterns(factsOf(t, srv)),
		values: map[string]string{
			"{$}": "", "{namespace}": "acme", "{job_id}": waitingDestroyJob, "{collection}": "default",
			"{tool}": "opentofu", "{name}": "web", "{revision}": "1",
		},
	}
	s.seed(t, waiting)

	return s
}

// seededObject is the ID of an object in the answer of its API.
type seededObject struct {
	ID string `json:"id"`
}

// seed makes the objects of the server through its API, with the access token
// of the administrator.
func (s staleServer) seed(t *testing.T, waiting *job.Job) {
	t.Helper()

	const state = `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[]}`

	s.admin(t, http.MethodPost, "/api/server/namespaces", `{"name":"acme"}`, nil)
	s.admin(t, "LOCK", "/tofu/state/acme/web", `{"ID":"seed"}`, nil)
	s.admin(t, http.MethodPost, "/tofu/state/acme/web?ID=seed", state, nil)

	var (
		workspace, version struct {
			Data seededObject `json:"data"`
		}
		profile seededObject
	)

	s.admin(t, http.MethodGet, "/api/v2/organizations/acme/workspaces/web", "", &workspace)
	s.admin(t, http.MethodGet, "/api/v2/workspaces/"+workspace.Data.ID+"/current-state-version", "", &version)
	s.admin(t, http.MethodPost, "/api/dustpan/v1/namespaces/acme/profiles",
		`{"name":"aws","document":"schemaVersion: 1\nvalues:\n  key: { $secret: hidden }\n"}`, &profile)

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatalf("unit: %v", err)
	}

	waiting.Spec.Unit = unit.WithUnitID(workspace.Data.ID)
	s.values["{unit_id}"] = workspace.Data.ID
	s.values["{state_version_id}"] = version.Data.ID
	s.values["{profile}"] = profile.ID
}

// admin sends one request with the access token of the administrator. It
// decodes the answer into out when out is not nil.
func (s staleServer) admin(t *testing.T, method, path, body string, out any) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+adminToken)

	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body.String())
	}

	if out == nil {
		return
	}

	if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
		t.Fatalf("%s %s: decode the answer: %v", method, path, err)
	}
}

// privatePatterns returns each served pattern that needs a credential. The
// deletes come last, and the delete of the namespace comes after them, because
// they remove the objects of the other requests.
func privatePatterns(f routeFacts) []string {
	var out []string

	for _, source := range f.sources {
		for _, pattern := range source.Patterns {
			_, public := publicRoutes[pattern]
			if !public && pattern != maintenanceEnter && strings.Contains(pattern, " ") {
				out = append(out, pattern)
			}
		}
	}

	rank := func(pattern string) int {
		switch {
		case pattern == "DELETE /api/server/namespaces/{namespace}":
			return 2
		case strings.HasPrefix(pattern, http.MethodDelete+" "):
			return 1
		default:
			return 0
		}
	}

	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a, b))
	})

	return slices.Compact(out)
}

// staleRequest is what one request of the sweep adds to the method and the
// path: the query, the body and the headers.
type staleRequest struct {
	headers map[string]string
	query   string
	body    string
}

// staleRequests returns the requests that the sweep sends to pattern. An empty
// object with no more headers reaches most of the routes. The other routes
// check their input first, so they get an input that is valid.
func staleRequests(pattern string) []staleRequest {
	const (
		namespaced = "/api/dustpan/v1/namespaces/{namespace}"
		reveal     = "?showSecrets=true"
	)

	var (
		digest = strings.Repeat("a", 64)
		match  = map[string]string{"If-Match": `"1"`}
		merge  = map[string]string{
			"Idempotency-Key": "fresh-step-sweep", "Content-Type": "application/merge-patch+json", "If-Match": `"0"`,
		}
	)

	special := map[string]staleRequest{
		approvalsPattern: {headers: nil, query: "", body: `{"verdict":"approve"}`},
		confirmationsPattern: {headers: nil, query: "", body: `{"verdict":"approve","planBinding":{"displaySha256":"` +
			digest + `","applySha256":"` + digest + `","stateVersion":"1"}}`},
		"POST " + namespaced + "/trust-rules": {headers: nil, query: "", body: `{"name":"ci",` +
			`"issuer":"https://ci.example","audience":"dustpan","keySource":"discovery","principal":"` + consolePerson +
			`","conditions":[{"claim":"sub","values":["a"]}]}`},
		"POST " + namespaced + "/trust-bundles":           {headers: nil, query: "", body: `{"pem":"x"}`},
		"PATCH " + namespaced + "/trust-bundles/{bundle}": {headers: match, query: "", body: `{"pem":"x"}`},
		"PATCH " + namespaced + "/trust-rules/{rule_id}":  {headers: match, query: "", body: `{"name":"ci"}`},
		"PATCH " + namespaced + "/issuer": {
			headers: map[string]string{"If-Match": `"issuer.0"`}, query: "", body: `{"includeActorName":true}`,
		},
		"PATCH /api/dustpan/v1/settings": {
			headers: merge, query: "", body: `{"` + access.SettingCollectionUnitCap + `":20000}`,
		},
		"GET " + namespaced + "/profiles/{profile}/revisions/{revision}": {headers: nil, query: reveal, body: ""},
		"GET " + namespaced + "/profiles/{profile}/diff": {
			headers: nil,
			query:   reveal + "&from=1&to=1",
			body:    "",
		},
	}

	if q, ok := special[pattern]; ok {
		return []staleRequest{q}
	}

	return []staleRequest{
		{headers: nil, query: "", body: "{}"},
		{headers: map[string]string{"Idempotency-Key": "fresh-step-sweep", "If-Match": `"1"`}, query: "", body: "{}"},
	}
}

// signInHint is the field that names the path of a sign-in.
type signInHint struct {
	Reauthenticate string `json:"reauthenticate"`
}

// tfeRefusal is one error of the TFE-compatible API.
type tfeRefusal struct {
	Code string     `json:"code"`
	Meta signInHint `json:"meta"`
}

// refusedStep is the part of an error body that names a missing fresh step, in
// the form of the TFE-compatible API and in the form of every other API.
type refusedStep struct {
	ErrorCode      string       `json:"errorCode"`
	Reauthenticate string       `json:"reauthenticate"`
	Errors         []tfeRefusal `json:"errors"`
}

// noFactorText is in the refusal of a person who has no step that counts. No
// sign-in helps this person before the enrollment of a factor, so the refusal
// names no path.
const noFactorText = "this person has no factor"

// signInPathOf returns the sign-in path that body names, and false for a body
// that does not refuse a missing fresh step.
func signInPathOf(body []byte) (string, bool) {
	var got refusedStep
	if err := json.Unmarshal(body, &got); err != nil {
		return "", false
	}

	if len(got.Errors) == 1 && got.Errors[0].Code == errcode.MFAFreshStepRequired {
		return got.Errors[0].Meta.Reauthenticate, true
	}

	return got.Reauthenticate, got.ErrorCode == errcode.MFAFreshStepRequired
}

// staleSession is a kind of console session of the sweep.
type staleSession struct {
	provider string
	// signIn is the path of a new sign-in of the session.
	signIn string
	// confirm is the path that the refusal of a job confirmation names.
	confirm string
	// step is the path that a route names that needs a step that counts, or ""
	// when the person has none.
	step string
}

const factorSignIn = "/api/dustpan/v1/sign-in/passkey/begin"

func staleSessions() []staleSession {
	const corp = "/api/server/sign-in/corp?fresh=1"

	return []staleSession{
		{provider: "corp", signIn: corp, confirm: corp, step: corp},
		{provider: "local", signIn: "/api/dustpan/v1/sign-in/password", confirm: factorSignIn, step: ""},
		{
			provider: "corp-ldap", signIn: "/api/dustpan/v1/sign-in/providers/corp-ldap/password",
			confirm: factorSignIn, step: "",
		},
	}
}

// probes returns at least one route for each place in the code that refuses a
// missing fresh step, with the sign-in path that its answer names. The sweep
// must reach each of them, so that it cannot pass on answers of other kinds.
func (c staleSession) probes() map[string]string {
	const namespaced = "/api/dustpan/v1/namespaces/{namespace}"

	return map[string]string{
		// Only a factor counts for the approval of a destroy.
		approvalsPattern:     factorSignIn,
		confirmationsPattern: c.confirm,

		// These routes read the time of the sign-in only.
		"POST " + namespaced + "/trust-rules":                                   c.signIn,
		"PATCH " + namespaced + "/trust-rules/{rule_id}":                        c.signIn,
		"POST " + namespaced + "/trust-bundles":                                 c.signIn,
		"PATCH " + namespaced + "/issuer":                                       c.signIn,
		"GET " + namespaced + "/profiles/{profile}/diff":                        c.signIn,
		"GET " + namespaced + "/profiles/{profile}/revisions/{revision}":        c.signIn,
		"POST /api/stacks/{namespace}/{project}/{stack}/state/{version}/reveal": c.signIn,
		"POST /api/v2/state-versions/{state_version_id}/actions/reveal":         c.signIn,
		"POST /api/server/first-administrator/redeem":                           c.signIn,

		"PATCH /api/dustpan/v1/settings":            c.step,
		"PUT /api/dustpan/v1/gates/{id}":            c.step,
		"POST /api/dustpan/v1/audit/chain":          c.step,
		"POST /api/dustpan/v1/break-glass/accounts": c.step,
		// The begin of a first passkey is the exception of a person with no
		// factor: it takes an enrollment code instead of a fresh step.
		"POST /api/dustpan/v1/me/tokens": c.step,
	}
}

// TestEveryFreshStepRefusalNamesTheSignIn sends a request with an old sign-in
// to every route of a server that has every module, for each kind of session.
// Each answer that asks for a fresh step must name the path of a sign-in in the
// field reauthenticate, so that a client can offer it.
//
// A route that refuses the input of the sweep before it asks for the step is
// not proved here. The writer of the tool-neutral APIs adds the path to each
// such refusal, and each other adapter has one place that builds it.
func TestEveryFreshStepRefusalNamesTheSignIn(t *testing.T) {
	t.Parallel()

	for _, c := range staleSessions() {
		t.Run(c.provider, func(t *testing.T) {
			t.Parallel()
			c.sweep(t)
		})
	}
}

func (c staleSession) sweep(t *testing.T) {
	t.Helper()

	s := newStaleServer(t)
	reached := map[string]string{}

	for _, pattern := range s.patterns {
		for _, q := range staleRequests(pattern) {
			rec := s.send(t, sessionStart{person: consolePerson, provider: c.provider, age: staleSignInAge}, pattern, q)

			path, refused := signInPathOf(rec.Body.Bytes())
			if !refused {
				continue
			}

			reached[pattern] = path

			if noStep := c.step == "" && strings.Contains(rec.Body.String(), noFactorText); (path == "") != noStep {
				t.Errorf("%s = %d %s, want the field reauthenticate: %t", pattern, rec.Code, rec.Body.String(), !noStep)
			}
		}
	}

	for pattern, want := range c.probes() {
		if got, ok := reached[pattern]; !ok || got != want {
			t.Errorf("%s: asked for a fresh step = %t with the path %q, want true with %q", pattern, ok, got, want)
		}
	}
}

// sessionStart is a console session of a test: the person, the provider, and the
// age of the sign-in.
type sessionStart struct {
	person   string
	provider string
	age      time.Duration
}

// send sends q to pattern from the new console session c.
func (s staleServer) send(t *testing.T, c sessionStart, pattern string, q staleRequest) *httptest.ResponseRecorder {
	t.Helper()

	entry := auditSessionStart(s.sessions.Now())

	_, secret, err := s.sessions.Start(t.Context(), entry, session.Start{
		AuthTime: entry.At.Add(-c.age), PrincipalID: c.person, Provider: c.provider,
		SourceIP: "192.0.2.1", UserAgent: "test", Generation: 0, Reason: "", Stored: nil, Alert: nil,
	})
	if err != nil {
		t.Fatalf("%s: start the console session: %v", pattern, err)
	}

	method, path, _ := strings.Cut(pattern, " ")
	path = wildcardPattern.ReplaceAllStringFunc(path, func(wildcard string) string {
		if value, ok := s.values[wildcard]; ok {
			return value
		}

		return "zz"
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	req := httptest.NewRequestWithContext(ctx, method, path+q.query, strings.NewReader(q.body))
	req.Header.Set("Cookie", dustpanSessionCookie+"="+secret.Reveal())
	req.Header.Set(dustpanCSRFHeader, session.CSRFValue(secret))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Content-Type", "application/json")

	for name, value := range q.headers {
		req.Header.Set(name, value)
	}

	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)

	return rec
}

// auditSessionStart is the audit entry of the start of a console session at at.
func auditSessionStart(at time.Time) audit.Entry {
	return audit.Entry{
		At: at, Namespace: audit.ServerScope, Subject: consoleSetupActor, IDPSubject: "", TokenID: "",
		Action: "session:start", Object: "", Version: "", ValuePath: "", ValueCount: nil, Changes: nil,
		SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelConsole, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}
}
