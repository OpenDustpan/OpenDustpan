package server_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// trustDoc is the trust of a group.
type trustDoc struct {
	SetBy string `json:"setBy"`
	SetAt string `json:"setAt"`
}

// trustedGroupDoc is a group with its trust.
type trustedGroupDoc struct {
	Trust *trustDoc `json:"identityProviderTrust"`
	ID    string    `json:"id"`
}

// trustPath returns the path of the trust of the group with the ID id.
func trustPath(id string) string { return "/api/server/groups/" + id + "/trust" }

// trustGroup makes a group and returns its ID.
func (f accessFixture) trustGroup(t *testing.T) string {
	t.Helper()

	var g groupDoc
	f.as(t, "admin", apiCall{http.MethodPost, "/api/server/groups", `{"name":"ops"}`, http.StatusCreated}, &g)

	return g.ID
}

// seedSignInManager stores the person "mia" with a role that holds
// server:manage-sign-in and server:read-principals.
func (f accessFixture) seedSignInManager(t *testing.T) {
	t.Helper()

	f.seed(t, "mia", "", identity.Object{})

	var role roleDoc
	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/roles",
		`{"name":"sign-in-manager","actions":["server:manage-sign-in","server:read-principals"]}`, http.StatusCreated,
	}, &role)
	f.seedReachGrant(t, "grt-mia-sign-in", "mia", role.ID, identity.ServerObject())
}

// trustOf reads the group through the API.
func (f accessFixture) trustOf(t *testing.T, id string) trustedGroupDoc {
	t.Helper()

	var one trustedGroupDoc
	f.as(t, "admin", apiCall{http.MethodGet, "/api/server/groups/" + id, "", http.StatusOK}, &one)

	var list struct {
		Groups []trustedGroupDoc `json:"groups"`
	}
	f.as(t, "admin", apiCall{http.MethodGet, "/api/server/groups", "", http.StatusOK}, &list)

	for _, g := range list.Groups {
		if g.ID == id && (g.Trust == nil) != (one.Trust == nil) {
			t.Fatalf("the list shows the trust %+v, and the group shows %+v", g.Trust, one.Trust)
		}
	}

	return one
}

// trustCall is one request to the trust of a group: a console session of
// subject that signed in age before now.
type trustCall struct {
	subject, method, path, body string
	age                         time.Duration
}

func (f accessFixture) trustRequest(t *testing.T, c trustCall) *httptest.ResponseRecorder {
	t.Helper()

	cookie, csrf := f.sessionOf(t, c.subject, f.sessions.Now().Add(-c.age))

	req := httptest.NewRequestWithContext(t.Context(), c.method, c.path, strings.NewReader(c.body))
	req.AddCookie(cookie)
	req.Header.Set(server.CSRFHeader, csrf)
	req.Header.Set("Sec-Fetch-Site", "same-origin")

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)

	return rec
}

// mustTrust sends one request as mia with a sign-in now, and fails unless it
// answers 204.
func (f accessFixture) mustTrust(t *testing.T, method, path string) {
	t.Helper()

	rec := f.trustRequest(t, trustCall{subject: "mia", method: method, path: path, body: "", age: 0})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("%s %s = %d %s, want 204", method, path, rec.Code, rec.Body.String())
	}
}

// TestGroupTrustRoundTrip sets and clears the trust of a group as a person that
// covers it. The group shows the setter and the time, and each change writes
// one entry with the old and the new value.
func TestGroupTrustRoundTrip(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	f.seedSignInManager(t)
	id := f.trustGroup(t)
	path := trustPath(id)

	if got := f.trustOf(t, id); got.Trust != nil {
		t.Fatalf("trust of a new group = %+v, want null", got.Trust)
	}

	f.mustTrust(t, http.MethodPut, path)

	got := f.trustOf(t, id)
	if got.Trust == nil || got.Trust.SetBy != "mia" || got.Trust.SetAt == "" {
		t.Fatalf("trust = %+v, want the setter mia and the time", got.Trust)
	}

	e := auditEntryOf(t, f, "mia", identity.ActionServerManageSignIn, audit.OutcomeSuccess)
	if e.Object != "group:"+id || !hasTrustChange(e, "off", "on") {
		t.Fatalf("entry = %+v, want the change from off to on of the group", e)
	}

	f.mustTrust(t, http.MethodDelete, path)

	if got := f.trustOf(t, id); got.Trust != nil {
		t.Fatalf("trust after the clear = %+v, want null", got.Trust)
	}
}

func hasTrustChange(e audit.Entry, from, to string) bool {
	for _, c := range e.Changes {
		if c.Key == "trustedFromIdentityProvider" && c.Old != nil && *c.Old == from && c.New == to {
			return true
		}
	}

	return false
}

// trustRefusal is one refused trust change. An empty code or reason checks
// nothing.
type trustRefusal struct {
	name, subject, body, code, reason string
	age                               time.Duration
	operator                          bool
	status                            int
	outcome                           audit.Outcome
}

// TestGroupTrustRefusals sends each refused trust change to the route. Each one
// leaves the trust as it was and writes one entry for the caller.
func TestGroupTrustRefusals(t *testing.T) {
	t.Parallel()

	tests := []trustRefusal{
		{
			name: "a stale step", subject: "mia", body: "", code: errcode.MFAFreshStepRequired, reason: "",
			age: 48 * time.Hour, operator: false, status: http.StatusForbidden, outcome: audit.OutcomeFailure,
		},
		{
			name: "no action", subject: "ann", body: "", code: "", reason: "",
			age: 0, operator: false, status: http.StatusForbidden, outcome: audit.OutcomeDenied,
		},
		{
			name: "an uncovered reach", subject: "mia", body: "", code: "",
			reason: "installation:manage-gates on the installation",
			age:    0, operator: true, status: http.StatusForbidden, outcome: audit.OutcomeFailure,
		},
		{
			name: "a JSON body", subject: "mia", body: `{"trusted":true}`, code: errcode.RequestBodyInvalid, reason: "",
			age: 0, operator: false, status: http.StatusBadRequest, outcome: audit.OutcomeFailure,
		},
		{
			name: "one space as the body", subject: "mia", body: " ", code: errcode.RequestBodyInvalid, reason: "",
			age: 0, operator: false, status: http.StatusBadRequest, outcome: audit.OutcomeFailure,
		},
	}

	for i := range tests {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			t.Run(method+" "+tests[i].name, func(t *testing.T) {
				t.Parallel()
				checkTrustRefusal(t, method, &tests[i])
			})
		}
	}
}

func checkTrustRefusal(t *testing.T, method string, tc *trustRefusal) {
	t.Helper()

	f := newAccessFixture(t)
	f.seedSignInManager(t)
	id := f.trustGroup(t)
	path := trustPath(id)

	// The clear starts from a trusted group.
	decision := ""

	if method == http.MethodDelete {
		f.mustTrust(t, http.MethodPut, path)

		decision = `,"trustIdentityProvider":true`
	}

	// The group then holds a role that the caller does not cover.
	if tc.operator {
		f.as(t, "admin", apiCall{
			http.MethodPost, "/api/server/grants",
			`{"subject":"group:` + id + `#member","role":"` + access.RoleInstallationOperator + `"` + decision + `}`,
			http.StatusCreated,
		}, nil)
	}

	rec := f.trustRequest(t, trustCall{subject: tc.subject, method: method, path: path, body: tc.body, age: tc.age})
	if rec.Code != tc.status {
		t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body.String(), tc.status)
	}

	if got := decodeErrorBody(t, rec); tc.code != "" && got.ErrorCode != tc.code {
		t.Fatalf("code = %q, want %q", got.ErrorCode, tc.code)
	}

	if trusted := f.trustOf(t, id).Trust != nil; trusted != (method == http.MethodDelete) {
		t.Fatalf("trusted = %t after a refused %s", trusted, method)
	}

	e := auditEntryOf(t, f, tc.subject, identity.ActionServerManageSignIn, tc.outcome)
	if !strings.Contains(e.Reason, tc.reason) {
		t.Fatalf("reason = %q, want it to hold %q", e.Reason, tc.reason)
	}
}

// TestGroupTrustRefusesAToken proves that an access token sets no trust while
// the server asks for a fresh step.
func TestGroupTrustRefusesAToken(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	f.seedSignInManager(t)
	id := f.trustGroup(t)
	path := trustPath(id)

	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		rec := f.asToken(t, "mia", method, path, nil)
		if rec.Code != http.StatusForbidden || decodeErrorBody(t, rec).ErrorCode != errcode.MFAFreshStepRequired {
			t.Fatalf("%s with a token = %d %s, want 403 %s", method, rec.Code, rec.Body.String(),
				errcode.MFAFreshStepRequired)
		}
	}

	if f.trustOf(t, id).Trust != nil {
		t.Fatal("a token set the trust")
	}
}

// TestGroupTrustUnknownGroup proves that hostile and unknown group IDs answer
// 404 and change nothing.
func TestGroupTrustUnknownGroup(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	f.seedSignInManager(t)
	id := f.trustGroup(t)

	for _, bad := range []string{"grp-unknown", "%27%20OR%20%271%27=%271", "%25", "..%2F" + id, id + "%00"} {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			rec := f.trustRequest(t, trustCall{
				subject: "mia", method: method, path: trustPath(bad), body: "", age: 0,
			})
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s of the group %q = %d %s, want 404", method, bad, rec.Code, rec.Body.String())
			}
		}
	}

	if f.trustOf(t, id).Trust != nil {
		t.Fatal("an unknown ID set the trust of a group")
	}
}

// TestOpenAClosedProtectedGroupIsRefused proves through the API that the holder
// of server:manage-groups cannot open a closed group with a reach that it does
// not have. The refusal has one failure entry, and the group stays closed.
func TestOpenAClosedProtectedGroupIsRefused(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	id := f.trustGroup(t)
	path := "/api/server/groups/" + id

	f.seed(t, "gus", "", identity.Object{})

	var role roleDoc
	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/roles",
		`{"name":"group-manager","actions":["server:manage-groups","server:read-principals"]}`, http.StatusCreated,
	}, &role)
	f.seedReachGrant(t, "grt-gus", "gus", role.ID, identity.ServerObject())

	var group groupDoc
	f.as(t, "gus", apiCall{http.MethodPatch, path, `{"closedToIdentityProvider":true}`, http.StatusOK}, &group)

	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/grants",
		`{"subject":"group:` + id + `#member","role":"site-administrator"}`, http.StatusCreated,
	}, nil)

	f.asFresh(t, "gus", apiCall{
		http.MethodPatch, path, `{"closedToIdentityProvider":false}`, http.StatusForbidden,
	}, nil)

	e := auditEntryOf(t, f, "gus", identity.ActionServerManageGroups, audit.OutcomeFailure)
	if e.Object != principal.GroupRef(id) {
		t.Fatalf("object of the refusal = %q, want the group", e.Object)
	}

	f.as(t, "gus", apiCall{http.MethodPatch, path, `{"description":"Runs it"}`, http.StatusOK}, &group)

	if !group.ClosedToIdentityProvider {
		t.Fatalf("group = %+v, want it closed", group)
	}

	f.asFresh(t, "admin", apiCall{http.MethodPatch, path, `{"closedToIdentityProvider":false}`, http.StatusOK}, &group)

	if group.ClosedToIdentityProvider {
		t.Fatalf("group = %+v, want it open", group)
	}
}

// TestOpenAClosedGroupNeedsAFreshSignIn proves through the API that a fresh
// console sign-in opens a closed group, and that a stale one and an access token
// get the code that asks for a sign-in. A close and a rename need no step.
func TestOpenAClosedGroupNeedsAFreshSignIn(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	id := f.trustGroup(t)
	path := "/api/server/groups/" + id
	open := `{"closedToIdentityProvider":false}`

	f.as(t, "admin", apiCall{http.MethodPatch, path, `{"closedToIdentityProvider":true}`, http.StatusOK}, nil)
	f.as(t, "admin", apiCall{http.MethodPatch, path, `{"description":"Runs it"}`, http.StatusOK}, nil)

	var refused struct {
		ErrorCode string `json:"errorCode"`
	}

	f.as(t, "admin", apiCall{http.MethodPatch, path, open, http.StatusForbidden}, &refused)

	if refused.ErrorCode != errcode.MFAFreshStepRequired {
		t.Fatalf("code for an access token = %q, want the fresh step", refused.ErrorCode)
	}

	call := trustCall{subject: "admin", method: http.MethodPatch, path: path, body: open, age: 48 * time.Hour}

	f.seedSessionAdmin(t, "admin")

	rec := f.trustRequest(t, call)
	got := decodeErrorBody(t, rec)
	if rec.Code != http.StatusForbidden || got.ErrorCode != errcode.MFAFreshStepRequired {
		t.Fatalf("a stale sign-in = %d %q, want 403 and the fresh step", rec.Code, got.ErrorCode)
	}

	var group groupDoc
	f.as(t, "admin", apiCall{http.MethodGet, path, "", http.StatusOK}, &group)

	if !group.ClosedToIdentityProvider {
		t.Fatal("a refused request opened the group")
	}

	call.age = 0

	if rec = f.trustRequest(t, call); rec.Code != http.StatusOK {
		t.Fatalf("a fresh sign-in = %d %s, want 200", rec.Code, rec.Body.String())
	}
}
