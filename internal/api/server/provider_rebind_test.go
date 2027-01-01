package server_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

const (
	rebindPath = "/api/server/sign-in-providers/corp-ldap/rebind"
	rebindBody = `{"url":"ldaps://new.example.org","reason":"the directory moved"}`
	oldBinding = "ldap:ldaps://ldap.example.org#entryUUID"
)

// rebindDoc is the answer of a rebind.
type rebindDoc struct {
	ID            string `json:"id"`
	URL           string `json:"url"`
	PreviousURL   string `json:"previousURL"`
	Subject       string `json:"subject"`
	EndedSessions int64  `json:"endedSessions"`
	Principals    int64  `json:"principals"`
	Kept          int64  `json:"keptMemberships"`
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

	got, err := e.store.BindProvider(t.Context(), "corp-ldap", "ldap:ldaps://probe.example#entryUUID", e.clock.Now())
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
		ID: "corp-ldap", URL: "ldaps://new.example.org", PreviousURL: "ldaps://ldap.example.org",
		Subject: "entryUUID", EndedSessions: 1, Principals: 1, Kept: 0,
	}
	if got != want {
		t.Errorf("answer = %+v, want %+v", got, want)
	}

	if r := e.record(t); r != "ldap:ldaps://new.example.org#entryUUID" {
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
		code   string
		status int
	}{
		"no URL":              {`{"reason":"moved"}`, rebindPath, errcode.ProviderRebindInvalid, http.StatusBadRequest},
		"no reason":           {`{"url":"ldaps://new.example.org"}`, rebindPath, errcode.ProviderRebindInvalid, http.StatusBadRequest},
		"an empty reason":     {`{"url":"ldaps://new.example.org","reason":" "}`, rebindPath, errcode.AuditReasonInvalid, http.StatusBadRequest},
		"a forged log line":   {`{"url":"ldaps://new.example.org","reason":"a\nb"}`, rebindPath, errcode.AuditReasonInvalid, http.StatusBadRequest},
		"an unknown field":    {`{"url":"ldaps://new.example.org","reason":"a","force":true}`, rebindPath, errcode.ProviderRebindInvalid, http.StatusBadRequest},
		"another scheme":      {`{"url":"https://new.example.org","reason":"moved"}`, rebindPath, errcode.ProviderDirectoryURLInvalid, http.StatusBadRequest},
		"a password in a URL": {`{"url":"ldaps://u@new.example.org","reason":"moved"}`, rebindPath, errcode.ProviderDirectoryURLInvalid, http.StatusBadRequest},
		"a subject attribute that can change": {
			`{"url":"ldaps://new.example.org","reason":"moved","subject":"mail"}`, rebindPath,
			errcode.ProviderRebindInvalid, http.StatusBadRequest,
		},
		"another subject attribute": {
			`{"url":"ldaps://new.example.org","reason":"moved","subject":"objectGUID"}`, rebindPath,
			errcode.ProviderSubjectFixed, http.StatusConflict,
		},
		"an unknown ID": {rebindBody, "/api/server/sign-in-providers/ghost/rebind", errcode.ProviderNotFound, http.StatusNotFound},
		"an OpenID Connect ID": {
			rebindBody, "/api/server/sign-in-providers/beta/rebind", errcode.ProviderNotDirectory, http.StatusConflict,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newRebindEnv(t)
			e.makeSiteAdministrator(t)
			e.createBeta(t)

			rec := e.adminDo(t, http.MethodPost, tc.path, tc.body)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("rebind = %d %s, want %d with the code %q", rec.Code, rec.Body.String(), tc.status, tc.code)
			}

			e.wantNoRebind(t)
		})
	}
}

// TestStaticLDAPRebindOfALostRecord proves that a lost record needs the subject
// attribute in the body, and that the rebind then writes it.
func TestStaticLDAPRebindOfALostRecord(t *testing.T) {
	t.Parallel()

	// The person signed in through the directory, and no record exists.
	e := newProviderEnv(t)
	e.makeDirectoryPerson(t)
	e.makeSiteAdministrator(t)

	rec := e.adminDo(t, http.MethodPost, rebindPath, rebindBody)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "entryUUID or objectGUID") {
		t.Fatalf("rebind with no attribute = %d %s, want 400 with the two values", rec.Code, rec.Body.String())
	}

	rec = e.adminDo(t, http.MethodPost, rebindPath,
		`{"url":"ldaps://new.example.org","reason":"lost record","subject":""}`)
	if rec.Code != http.StatusBadRequest ||
		strings.Contains(rec.Body.String(), "record of the sign-in provider is lost") {
		t.Fatalf("rebind with an empty attribute = %d %s, want 400 for the value", rec.Code, rec.Body.String())
	}

	rec = e.adminDo(t, http.MethodPost, rebindPath,
		`{"url":"ldaps://new.example.org","reason":"lost record","subject":"objectGUID"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("rebind = %d %s, want 200", rec.Code, rec.Body.String())
	}

	if r := e.record(t); r != "ldap:ldaps://new.example.org#objectGUID" {
		t.Errorf("record = %q, want the new URL and the attribute", r)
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
				!strings.Contains(body, "ask a person who holds them") {
				t.Fatalf("rebind = %d %s, want 403 with the next step and without the person", rec.Code, body)
			}

			if r := e.record(t); r != oldBinding {
				t.Errorf("record = %q, want %q", r, oldBinding)
			}

			e.wantReachDenial(t)
		})
	}
}

// newStoredDirectoryEnv returns an env with the stored LDAP provider corp-ldap, one
// person of it, and a signed-in person who can only manage the sign-in.
func newStoredDirectoryEnv(t *testing.T) providerEnv {
	t.Helper()

	e := newProviderEnv(t)
	p := sessiontest.NewDirectoryConfig("corp-ldap", "ldaps://ldap.example.org")

	err := e.store.CreateProviderConfig(t.Context(), p, storetest.ServerChange(e.clock.Now(), "stored"), allowReach)
	if err != nil {
		t.Fatalf("store the provider: %v", err)
	}

	e.makeDirectoryPerson(t)
	e.makeSignInManager(t)

	return e
}

// TestLDAPProviderChangeNeedsTheReach proves that a caller without the reach of the
// people of a stored provider cannot change who answers as the directory: 403 and one
// denied entry with the missing actions. A change of another setting still works.
func TestLDAPProviderChangeNeedsTheReach(t *testing.T) {
	t.Parallel()

	const path = "/api/server/sign-in-providers/corp-ldap"

	for _, setting := range []string{
		`"caBundle":""`, `"startTLS":false`, `"groups":"off"`, `"groupBaseDn":"dc=org"`, `"groupFilter":"(cn=*)"`,
		`"groupMemberAttribute":"info"`, `"groupMemberOfAttribute":"info"`, `"groupNameAttribute":"info"`,
		`"userFilter":"(cn={user})"`, `"baseDn":"dc=org"`, `"disabledAttribute":""`,
	} {
		t.Run(setting, func(t *testing.T) {
			t.Parallel()

			e := newStoredDirectoryEnv(t)
			e.grantOnServer(t, "prn-zoe", access.RoleInstallationOperator)

			rec := e.adminDo(t, http.MethodPatch, path, `{"version":1,"ldap":{`+setting+`}}`)
			if body := rec.Body.String(); rec.Code != http.StatusForbidden || strings.Contains(body, "prn-zoe") ||
				!strings.Contains(body, "ask a person who holds them") {
				t.Fatalf("change = %d %s, want 403 with the next step and without the person", rec.Code, body)
			}

			e.wantReachDenial(t)

			rec = e.adminDo(t, http.MethodPatch, path, `{"version":1,"ldap":{"emailAttribute":"otherMail"}}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("change of another setting = %d %s, want 200", rec.Code, rec.Body.String())
			}
		})
	}
}

// TestLDAPProviderEnableNeedsTheReach proves that a caller without the reach of the people
// can disable a stored provider and turn off its automatic accounts, and cannot turn
// them on again: 403 and one denied entry with the missing actions.
func TestLDAPProviderEnableNeedsTheReach(t *testing.T) {
	t.Parallel()

	const path = "/api/server/sign-in-providers/corp-ldap"

	for _, field := range []string{"enabled", "autoCreate"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()

			e := newStoredDirectoryEnv(t)
			e.grantOnServer(t, "prn-zoe", access.RoleInstallationOperator)

			rec := e.adminDo(t, http.MethodPatch, path, `{"version":1,"`+field+`":false}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("turn off = %d %s, want 200", rec.Code, rec.Body.String())
			}

			rec = e.adminDo(t, http.MethodPatch, path, `{"version":2,"`+field+`":true}`)
			if body := rec.Body.String(); rec.Code != http.StatusForbidden || strings.Contains(body, "prn-zoe") ||
				!strings.Contains(body, "ask a person who holds them") {
				t.Fatalf("turn on = %d %s, want 403 with the next step and without the person", rec.Code, body)
			}

			e.wantTurnOnDenied(t, field)
		})
	}
}

// wantTurnOnDenied checks that a refused change of field to true left the provider with
// field off, and that the audit log has one denial with the missing actions.
func (e providerEnv) wantTurnOnDenied(t *testing.T, field string) {
	t.Helper()

	p, err := e.store.GetProviderConfig(t.Context(), "corp-ldap")
	if err != nil || p.Version != 2 || (p.Enabled && p.AutoCreate) {
		t.Errorf("provider = %+v, %v, want version 2 with %s off", p, err, field)
	}

	denied := slices.DeleteFunc(e.rebindEntries(t), func(a audit.Entry) bool {
		return a.Outcome != audit.OutcomeDenied
	})
	if len(denied) != 1 || !strings.HasPrefix(denied[0].Reason, "outside the reach of the caller: ") {
		t.Errorf("denied entries = %+v, want one with the missing actions", denied)
	}
}

// TestLDAPProviderCreateNeedsTheReach proves that a caller without the reach of the
// people of an ID cannot create its LDAP provider, for example after the operator removed
// the provider from the configuration: 403 and one denied entry with the missing actions.
// A caller with the reach can, and so can each caller for an ID with no people.
func TestLDAPProviderCreateNeedsTheReach(t *testing.T) {
	t.Parallel()

	const (
		path = "/api/server/sign-in-providers"
		body = `{"id":"corp-ldap","mode":"ldap","ldap":{"url":"ldaps://ldap.example.org","subject":"entryUUID",` +
			`"baseDn":"dc=org","userFilter":"(uid={user})","bindDn":"cn=x","bindPasswordRef":"env:BIND"}}`
	)

	for name, tc := range map[string]struct {
		env    func(t *testing.T) providerEnv
		role   string
		status int
	}{
		"without the reach": {newRebindEnv, access.RoleInstallationOperator, http.StatusForbidden},
		"with the reach":    {newRebindEnv, "", http.StatusCreated},
		"no people":         {newProviderEnv, "", http.StatusCreated},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := tc.env(t)
			e.makeSignInManager(t)

			if tc.role != "" {
				e.grantOnServer(t, "prn-zoe", tc.role)
			}

			rec := e.adminDo(t, http.MethodPost, path, body)
			if rec.Code != tc.status {
				t.Fatalf("create = %d %s, want %d", rec.Code, rec.Body.String(), tc.status)
			}

			if tc.status == http.StatusForbidden {
				e.wantCreateDenied(t, rec.Body.String())
			}
		})
	}
}

// wantCreateDenied checks that a refused create stored no provider, that its answer body
// has the next step and names no person, and that the audit log has the denial.
func (e providerEnv) wantCreateDenied(t *testing.T, body string) {
	t.Helper()

	if _, err := e.store.GetProviderConfig(t.Context(), "corp-ldap"); !errors.Is(err, session.ErrProviderNotFound) {
		t.Errorf("read after the refusal = %v, want ErrProviderNotFound", err)
	}

	if strings.Contains(body, "prn-zoe") || !strings.Contains(body, "ask a person who holds them") {
		t.Errorf("answer = %s, want the next step and no person", body)
	}

	e.wantReachDenial(t)
}

// TestLDAPProviderChangeWithTheReach proves that a caller with the reach of the people
// can change the certificate authority.
func TestLDAPProviderChangeWithTheReach(t *testing.T) {
	t.Parallel()

	e := newStoredDirectoryEnv(t)

	rec := e.adminDo(t, http.MethodPatch, "/api/server/sign-in-providers/corp-ldap",
		`{"version":1,"ldap":{"caBundle":""}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("change = %d %s, want 200", rec.Code, rec.Body.String())
	}
}

// wantRefusal checks that one entry came after the first before entries: a failure with
// the reason code, with the refused URL url or none, and with no secret of the request.
func (e providerEnv) wantRefusal(t *testing.T, before int, code, url string) {
	t.Helper()

	entries := e.rebindEntries(t)
	i := slices.IndexFunc(entries, func(a audit.Entry) bool { return a.Outcome == audit.OutcomeFailure })

	if len(entries) != before+1 || i < 0 || entries[i].Reason != code {
		t.Fatalf("entries = %+v, want one new failure with the reason %q", entries, code)
	}

	if strings.Contains(fmt.Sprintf("%+v", entries), "hidden-value") {
		t.Error("an entry holds the secret of the URL")
	}

	named := slices.ContainsFunc(entries[i].Changes, func(c audit.Change) bool { return c.Key == "refusedURL" })
	if named != (url != "") || (named && !hasChange(&entries[i], "refusedURL", url)) {
		t.Errorf("changes = %+v, want the refused URL %q", entries[i].Changes, url)
	}
}

// TestLDAPProviderRefusalAudit proves that the entry of a refused create, change or
// rebind has the error code of the answer as its reason and the directory URL of the
// request in its normal form, and that a URL with a secret stays out.
func TestLDAPProviderRefusalAudit(t *testing.T) {
	t.Parallel()

	const base = "/api/server/sign-in-providers"

	secret := fakecred.URL("ldaps", "u", "hidden-value", "other.example.org", "")

	for name, tc := range map[string]struct {
		method, path, body, code, url string
	}{
		"a create without LDAP settings": {
			http.MethodPost, base, `{"id":"corp-ldap","mode":"ldap"}`, errcode.ProviderInvalid, "",
		},
		"a create with two modes": {
			http.MethodPost, base, `{"id":"corp-ldap","mode":"ldap","ldap":{},"cas":{"serverURL":"https://other.example.org"}}`,
			errcode.ProviderInvalid, "",
		},
		"a change with no LDAP fields": {
			http.MethodPatch, base + "/corp-ldap", `{"version":1,"ldap":{}}`, errcode.ProviderInvalid, "",
		},
		"a create with a subject that can change": {
			http.MethodPost, base, `{"id":"corp-ldap","mode":"ldap","ldap":{"url":"LDAPS://Other.example.org:636/","subject":"mail"}}`,
			errcode.ProviderInvalid, "ldaps://other.example.org",
		},
		"a create with a password in the URL": {
			http.MethodPost, base, `{"id":"corp-ldap","mode":"ldap","ldap":{"url":"` + secret + `"}}`,
			errcode.ProviderInvalid, "",
		},
		"a create with a query in the URL": {
			http.MethodPost, base, `{"id":"corp-ldap","mode":"ldap","ldap":{"url":"ldaps://other.example.org?hidden-value"}}`,
			errcode.ProviderInvalid, "",
		},
		"a create with a host that is not ASCII": {
			http.MethodPost, base, `{"id":"corp-ldap","mode":"ldap","ldap":{"url":"ldaps://\u202eother.example.org"}}`,
			errcode.ProviderInvalid, "",
		},
		"a rebind to a host that is not ASCII": {
			http.MethodPost, rebindPath, `{"url":"ldaps://b\u00f6se.example.org","reason":"moved"}`, "", "",
		},
		"a change to another URL": {
			http.MethodPatch, base + "/corp-ldap", `{"version":1,"ldap":{"url":"LDAPS://Other.example.org"}}`,
			errcode.ProviderDirectoryFixed, "ldaps://other.example.org",
		},
		"a change with a password in the URL": {
			http.MethodPatch, base + "/corp-ldap", `{"version":1,"ldap":{"url":"` + secret + `"}}`, "", "",
		},
		"a change of an old version": {
			http.MethodPatch, base + "/corp-ldap", `{"version":7,"displayName":"x"}`, errcode.ProviderChanged, "",
		},
		"a rebind with no reason": {
			http.MethodPost, rebindPath, `{"url":"ldaps://Other.example.org"}`,
			errcode.ProviderRebindInvalid, "ldaps://other.example.org",
		},
		"a rebind with a password in the URL": {
			http.MethodPost, rebindPath, `{"url":"` + secret + `","reason":"moved"}`, "", "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newStoredDirectoryEnv(t)
			before := len(e.rebindEntries(t))

			rec := e.adminDo(t, tc.method, tc.path, tc.body)
			if rec.Code < http.StatusBadRequest || rec.Code >= http.StatusInternalServerError {
				t.Fatalf("answer = %d %s, want a refusal", rec.Code, rec.Body.String())
			}

			code := errorCodeOf(t, rec.Body.String())
			if code == "" || (tc.code != "" && code != tc.code) {
				t.Errorf("code = %q, want %q", code, tc.code)
			}

			e.wantRefusal(t, before, code, tc.url)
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

	if code := errorCodeOf(t, rec.Body.String()); code != errcode.ProviderHasPeople {
		t.Errorf("error code = %q, want %q", code, errcode.ProviderHasPeople)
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
