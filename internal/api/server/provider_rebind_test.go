package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

const (
	rebindPath = "/api/server/sign-in-providers/corp-ldap/rebind"
	rebindBody = `{"url":"ldaps://new.example.org","reason":"the directory moved"}`
	oldBinding = "ldap:ldaps://ldap.example.org"
)

// rebindDoc is the answer of a rebind.
type rebindDoc struct {
	ID            string `json:"id"`
	URL           string `json:"url"`
	PreviousURL   string `json:"previousURL"`
	EndedSessions int64  `json:"endedSessions"`
	Principals    int64  `json:"principals"`
}

// newRebindEnv returns an env in which corp-ldap, a provider that this server
// is not configured with, has a recorded directory and one person with a
// console session.
func newRebindEnv(t *testing.T) providerEnv {
	t.Helper()

	e := newProviderEnv(t)
	at := e.clock.Now()

	if _, err := e.store.BindProvider(t.Context(), "corp-ldap", oldBinding, at); err != nil {
		t.Fatalf("bind: %v", err)
	}

	e.makeDirectoryPerson(t)

	return e
}

// makeDirectoryPerson stores the person zoe of corp-ldap with a console
// session.
func (e providerEnv) makeDirectoryPerson(t *testing.T) {
	t.Helper()

	at := e.clock.Now()
	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-zoe", Subject: "corp-ldap:zoe",
		DisplayName: "Zoe", Kind: principal.KindPerson, Source: principal.SourceLDAP, Namespace: "", GroupCount: 0,
		BreakGlass: false,
	}
	if err := e.store.CreatePrincipal(t.Context(), p, storetest.ServerChange(at, principal.Ref(p.ID))); err != nil {
		t.Fatalf("create the person: %v", err)
	}

	ss := session.Session{
		CreatedAt: at, LastSeenAt: at, AuthTime: at, EndedAt: time.Time{}, ID: "ses-zoe", PrincipalID: p.ID,
		Provider: "corp-ldap", EndReason: "", SignInReason: "", SourceIP: "", UserAgent: "", Generation: 1,
	}

	_, err := e.store.CreateSession(
		t.Context(), ss, session.Digest{1}, storetest.ServerChange(at, session.FullRef(p.ID, ss.ID)),
	)
	if err != nil {
		t.Fatalf("create the session: %v", err)
	}
}

// record returns the recorded binding of corp-ldap.
func (e providerEnv) record(t *testing.T) string {
	t.Helper()

	got, err := e.store.BindProvider(t.Context(), "corp-ldap", "ldap:ldaps://probe.example", e.clock.Now())
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}

	return got
}

// rebindEntries returns the audit entries of corp-ldap.
func (e providerEnv) rebindEntries(t *testing.T) []audit.Entry {
	t.Helper()

	return slices.DeleteFunc(e.serverEntries(t), func(a audit.Entry) bool {
		return a.Object != "sign-in-provider:corp-ldap"
	})
}

// zoeActive reports whether the session of the person of corp-ldap is active.
func (e providerEnv) zoeActive(t *testing.T) bool {
	t.Helper()

	got, err := e.store.GetSession(t.Context(), "ses-zoe")
	if err != nil {
		t.Fatalf("get the session: %v", err)
	}

	return got.EndedAt.IsZero()
}

// TestStaticLDAPRebind proves that a site administrator binds the ID of an
// LDAP provider of the configuration to another directory, also while the
// server runs without that provider, and that the sessions of its people end.
func TestStaticLDAPRebind(t *testing.T) {
	t.Parallel()

	e := newRebindEnv(t)
	e.makeSiteAdministrator(t)

	rec := e.adminDo(t, http.MethodPost, rebindPath, rebindBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("rebind = %d %s, want 200", rec.Code, rec.Body.String())
	}

	var got rebindDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}

	want := rebindDoc{
		ID: "corp-ldap", URL: "ldaps://new.example.org", PreviousURL: "ldaps://ldap.example.org", EndedSessions: 1,
		Principals: 1,
	}
	if got != want {
		t.Errorf("answer = %+v, want %+v", got, want)
	}

	if r := e.record(t); r != "ldap:ldaps://new.example.org" {
		t.Errorf("record = %q, want the new URL", r)
	}

	if e.zoeActive(t) {
		t.Error("the session of the person is active, want it ended")
	}

	entries := e.rebindEntries(t)
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeSuccess || entries[0].Reason != "the directory moved" {
		t.Errorf("entries = %+v, want one success with the reason", entries)
	}
}

// TestStaticLDAPRebindRefusals sends each request that the route must refuse
// and checks that nothing changed and that the audit log has the refusal.
func TestStaticLDAPRebindRefusals(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		body   string
		path   string
		status int
	}{
		"no URL":              {`{"reason":"moved"}`, rebindPath, http.StatusBadRequest},
		"no reason":           {`{"url":"ldaps://new.example.org"}`, rebindPath, http.StatusBadRequest},
		"an empty reason":     {`{"url":"ldaps://new.example.org","reason":" "}`, rebindPath, http.StatusBadRequest},
		"a forged log line":   {`{"url":"ldaps://new.example.org","reason":"a\nb"}`, rebindPath, http.StatusBadRequest},
		"an unknown field":    {`{"url":"ldaps://new.example.org","reason":"a","force":true}`, rebindPath, http.StatusBadRequest},
		"another scheme":      {`{"url":"https://new.example.org","reason":"moved"}`, rebindPath, http.StatusBadRequest},
		"a password in a URL": {`{"url":"ldaps://u@new.example.org","reason":"moved"}`, rebindPath, http.StatusBadRequest},
		"an unknown ID":       {rebindBody, "/api/server/sign-in-providers/ghost/rebind", http.StatusNotFound},
		"an OpenID Connect ID": {
			rebindBody, "/api/server/sign-in-providers/beta/rebind", http.StatusConflict,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newRebindEnv(t)
			e.makeSiteAdministrator(t)
			e.createBeta(t)

			rec := e.adminDo(t, http.MethodPost, tc.path, tc.body)
			if rec.Code != tc.status {
				t.Fatalf("rebind = %d %s, want %d", rec.Code, rec.Body.String(), tc.status)
			}

			e.wantNoRebind(t)
		})
	}
}

// wantNoRebind checks that the record and the session of corp-ldap are as
// they were and that no alert exists.
func (e providerEnv) wantNoRebind(t *testing.T) {
	t.Helper()

	if r := e.record(t); r != oldBinding {
		t.Errorf("record = %q, want %q", r, oldBinding)
	}

	if !e.zoeActive(t) {
		t.Error("the session of the person ended, want it active")
	}

	if got := e.rebindAlerts(t); len(got) != 0 {
		t.Errorf("alerts = %d, want 0", len(got))
	}
}

// rebindAlerts returns the alerts of a rebind.
func (e providerEnv) rebindAlerts(t *testing.T) []notify.Notification {
	t.Helper()

	all, err := e.store.Notifications().After(t.Context(), notify.ServerScope(), 0, 100)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}

	return slices.DeleteFunc(all, func(n notify.Notification) bool { return n.Type != notify.SignInProviderRebound })
}

// TestStaticLDAPRebindNeedsTheReach proves that a caller with the action of
// the route, but without the reach of the people, gets 403 and a denied entry
// that names the missing actions.
func TestStaticLDAPRebindNeedsTheReach(t *testing.T) {
	t.Parallel()

	for name, disabled := range map[string]bool{"an active person": false, "a disabled person": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newRebindEnv(t)
			e.makeSignInManager(t)
			e.grantOnServer(t, "prn-zoe", access.RoleInstallationOperator)

			if disabled {
				e.disableZoe(t)
			}

			rec := e.adminDo(t, http.MethodPost, rebindPath, rebindBody)
			if body := rec.Body.String(); rec.Code != http.StatusForbidden || strings.Contains(body, "prn-zoe") ||
				!strings.Contains(body, "ask a person who holds them, or use the bootstrap administrator token") {
				t.Fatalf("rebind = %d %s, want 403 with the next step and without the person", rec.Code, body)
			}

			if r := e.record(t); r != oldBinding {
				t.Errorf("record = %q, want %q", r, oldBinding)
			}

			e.wantReachDenial(t)
		})
	}
}

// disableZoe disables the person of the directory.
func (e providerEnv) disableZoe(t *testing.T) {
	t.Helper()

	change := storetest.ServerChange(e.clock.Now(), principal.Ref("prn-zoe"))
	if err := e.store.DisablePrincipal(t.Context(), "prn-zoe", change); err != nil {
		t.Fatalf("disable the person: %v", err)
	}
}

// wantReachDenial checks that the only audit entry of a rebind is a denial that
// names the missing actions.
func (e providerEnv) wantReachDenial(t *testing.T) {
	t.Helper()

	entries := e.rebindEntries(t)
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied ||
		!strings.HasPrefix(entries[0].Reason, "outside the reach of the caller: ") {
		t.Fatalf("entries = %+v, want one denial with the missing actions", entries)
	}
}

// makeSignInManager gives the signed-in person a role that holds only
// server:manage-sign-in.
func (e providerEnv) makeSignInManager(t *testing.T) {
	t.Helper()

	_, body := e.readSession(t, e.freshSignIn(t))

	person, err := e.store.GetPrincipalBySubject(t.Context(), body.Subject)
	if err != nil {
		t.Fatalf("read the signed-in person: %v", err)
	}

	at := e.clock.Now()
	role := access.Role{
		CreatedAt: at, UpdatedAt: at, ID: "rol-sign-in", Name: "sign-in-manager", Description: "",
		Actions: []identity.Action{identity.ActionServerManageSignIn}, BuiltIn: false,
	}

	if err := e.store.CreateRole(t.Context(), role, storetest.ServerChange(at, "role:"+role.ID)); err != nil {
		t.Fatalf("create the role: %v", err)
	}

	e.grantOnServer(t, person.ID, role.ID)
}

// TestOtherProviderTakesNoDirectory proves that a create of an OpenID Connect
// provider cannot take the people of a directory whose record was lost.
func TestOtherProviderTakesNoDirectory(t *testing.T) {
	t.Parallel()

	e := newProviderEnv(t)
	e.makeSiteAdministrator(t)
	e.makeDirectoryPerson(t)

	body := strings.Replace(e.betaBody(), `"id":"beta"`, `"id":"corp-ldap"`, 1)

	rec := e.adminDo(t, http.MethodPost, "/api/server/sign-in-providers", body)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "use another ID") {
		t.Fatalf("create = %d %s, want 409 with the next step", rec.Code, rec.Body.String())
	}

	if got := errorCodeOf(t, rec.Body.String()); got != "provider.has-people" {
		t.Errorf("errorCode = %q, want provider.has-people", got)
	}

	if !e.zoeActive(t) {
		t.Error("the refused create ended the session of the directory user")
	}
}

// TestLDAPProviderAlert proves that a rebind raises one alert for the
// administrators, and that a refused rebind raises none.
func TestLDAPProviderAlert(t *testing.T) {
	t.Parallel()

	e := newRebindEnv(t)
	e.makeSiteAdministrator(t)

	if rec := e.adminDo(t, http.MethodPost, rebindPath, `{"url":"ldaps://new.example.org","reason":""}`); rec.Code !=
		http.StatusBadRequest {
		t.Fatalf("rebind with no reason = %d, want 400", rec.Code)
	}

	if got := e.rebindAlerts(t); len(got) != 0 {
		t.Fatalf("alerts after a refusal = %d, want 0", len(got))
	}

	if rec := e.adminDo(t, http.MethodPost, rebindPath, rebindBody); rec.Code != http.StatusOK {
		t.Fatalf("rebind = %d %s, want 200", rec.Code, rec.Body.String())
	}

	got := e.rebindAlerts(t)
	if len(got) != 1 || !got[0].Recipients[0].Admins || got[0].Attributes["new-url"] != "ldaps://new.example.org" {
		t.Errorf("alerts = %+v, want one for the administrators with the new URL", got)
	}
}
