package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// ownStatusEnv makes six own tokens of the signed-in person and returns the
// IDs by name: a disabled, a revoked, an expired, two expiring and a far
// token.
func ownStatusEnv(t *testing.T) (signInEnv, *http.Cookie, map[string]string) {
	t.Helper()

	e := newSignInEnvWith(t, signInEnvOptions{
		autoCreate: true, noPolicyRoutes: false, noGateEngine: false, stored: nil, authz: nil, namespaces: nil,
		hostile: nil, passwords: nil, failPolicyRead: nil, idempotency: false, failTempAdminRead: false,
		wrapGates:     nil,
		passes:        nil,
		wrapUnitLocks: nil,
		lockout:       nil,
	})
	sess := e.freshSignIn(t)

	_, body := e.readSession(t, sess)

	owner, err := e.store.GetPrincipalBySubject(t.Context(), body.Subject)
	if err != nil {
		t.Fatalf("principal of the session: %v", err)
	}

	caller := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Subject: owner.Subject, DisplayName: "",
		Admin: false, TokenID: "", TokenExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: identity.CredentialSession, JobID: "",
	}
	entry := audit.Entry{
		At: e.clock.Now(), Namespace: "", Subject: owner.Subject, IDPSubject: "", TokenID: "",
		Action: string(identity.ActionTokenManageOwn), Object: "", Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI, Kind: "",
		Outcome: "", RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}
	svc := newAccessTokens(t, e.store, e.clock)
	ids := map[string]string{}

	mk := func(name string, life time.Duration) {
		tok, _, createErr := svc.Create(t.Context(), caller, entry, accesstoken.ScopeOwn, accesstoken.Input{
			ExpiresAt: e.clock.Now().Add(life), PrincipalID: owner.ID, Name: name,
		})
		if createErr != nil {
			t.Fatalf("create %s: %v", name, createErr)
		}

		ids[name] = tok.ID
	}

	// The sweep and the list read the clock of the database and of the
	// handler. The tokens start three hours in the past, so a sweep with an
	// inactivity period of one hour ends the token that exists at that time,
	// and the expiry of the expired token lies two hours in the past.
	e.clock.Add(-3 * time.Hour)

	mk("disabled", 30*24*time.Hour)

	sweepEntry := func(at time.Time, object string) audit.Entry {
		return audit.Entry{
			At: at, Namespace: audit.ServerScope, Subject: "@test-sweep", IDPSubject: "", TokenID: "",
			Action: string(identity.ActionServerManageTokens), Object: object, Version: "", ValuePath: "",
			ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI,
			Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "",
			Hash: "", Sequence: 0, FenceVersion: 0, Reason: "test", PrincipalKind: "", JobID: "", Origin: nil,
		}
	}

	res, err := e.store.SweepInactive(t.Context(),
		accesstoken.Sweep{Inactivity: time.Hour, Tokens: true, Accounts: false}, sweepEntry)
	// The environment seeds a token of its own, which the sweep may end too.
	if err != nil || !slices.ContainsFunc(res.Tokens, func(s accesstoken.SweptToken) bool {
		return s.ID == ids["disabled"]
	}) {
		t.Fatalf("sweep = %d tokens, %v, want the disabled token among them", len(res.Tokens), err)
	}

	mk("revoked", 30*24*time.Hour)
	mk("expired", time.Hour)
	mk("imminent", 2*24*time.Hour+3*time.Hour)
	mk("expiring", 13*24*time.Hour+3*time.Hour)
	mk("active", 100*24*time.Hour)

	ids["other-expired"] = otherPersonEndedToken(t, e, svc)

	if err := svc.Revoke(t.Context(), caller, entry, accesstoken.ScopeOwn, ids["revoked"]); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	e.clock.Add(3 * time.Hour)

	return e, sess, ids
}

// otherPersonEndedToken makes a second person with a token that expires in one
// hour, so that the token has ended when the list runs, and answers its ID. No
// own list of the signed-in person may show it.
func otherPersonEndedToken(t *testing.T, e signInEnv, svc *accesstoken.Service) string {
	t.Helper()

	at := e.clock.Now()
	other := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-other-person",
		Subject: "corp:other-person", DisplayName: "Other", Kind: principal.KindPerson,
		Source: principal.SourceOIDC, Namespace: "", GroupCount: 0, BreakGlass: false,
	}

	seed := storetest.ServerChange(at, "principal:"+other.ID)
	if err := e.store.CreatePrincipal(t.Context(), other, seed); err != nil {
		t.Fatalf("seed the other person: %v", err)
	}

	caller := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Subject: other.Subject, DisplayName: "",
		Admin: false, TokenID: "", TokenExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: identity.CredentialSession, JobID: "",
	}
	entry := audit.Entry{
		At: at, Namespace: "", Subject: other.Subject, IDPSubject: "", TokenID: "",
		Action: string(identity.ActionTokenManageOwn), Object: "", Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI, Kind: "",
		Outcome: "", RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}

	tok, _, err := svc.Create(t.Context(), caller, entry, accesstoken.ScopeOwn, accesstoken.Input{
		ExpiresAt: at.Add(time.Hour), PrincipalID: other.ID, Name: "other-expired",
	})
	if err != nil {
		t.Fatalf("create the token of the other person: %v", err)
	}

	return tok.ID
}

// listOwnNames lists the own tokens with the query and answers the status
// code and the sorted names of the tokens that the page holds.
func listOwnNames(
	t *testing.T, e signInEnv, sess *http.Cookie, ids map[string]string, query string,
) (int, []string) {
	t.Helper()

	rec := e.sendWithSession(t, http.MethodGet, sess, "/api/dustpan/v1/me/tokens"+query, "")

	var page struct {
		Tokens []tokenDoc `json:"tokens"`
	}

	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode %q: %v", rec.Body.String(), err)
		}
	}

	var got []string

	for _, tok := range page.Tokens {
		for name, id := range ids {
			if id == tok.ID {
				got = append(got, name)
			}
		}
	}

	slices.Sort(got)

	return rec.Code, got
}

// TestOwnTokenListStatusFilter proves that the own list takes status with
// the values active, expiring and ended, and refuses every other value and
// every name that the route does not declare.
func TestOwnTokenListStatusFilter(t *testing.T) {
	t.Parallel()

	e, sess, ids := ownStatusEnv(t)

	list := func(query string) (int, []string) {
		return listOwnNames(t, e, sess, ids, query)
	}

	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"", []string{"active", "disabled", "expired", "expiring", "imminent", "revoked"}},
		{"?status=", []string{"active", "disabled", "expired", "expiring", "imminent", "revoked"}},
		{"?status=active", []string{"active", "expiring", "imminent"}},
		{"?status=expiring", []string{"expiring", "imminent"}},
		{"?status=ended", []string{"disabled", "expired", "revoked"}},
	} {
		code, got := list(tc.query)
		if code != http.StatusOK || !slices.Equal(got, tc.want) {
			t.Errorf("GET me/tokens%s = %d %v, want 200 %v", tc.query, code, got, tc.want)
		}
	}

	for _, query := range []string{
		"?status=gone", "?status=ENDED", "?status=ended,active", "?status=ended%0d%0a",
		"?status=ended&status=active", "?status=ended&principal=prn-other", "?status=ended&limit=1",
		"?status=ended&cursor=x", "?principal=prn-other", "?limit=1", "?cursor=x",
	} {
		if code, got := list(query); code != http.StatusBadRequest || len(got) != 0 {
			t.Errorf("GET me/tokens%s = %d %v, want 400 and no token", query, code, got)
		}
	}
}

// TestOwnTokenListWarningFields checks the count and warning together.
// A missing field differs from an explicit null for an ended token.
func TestOwnTokenListWarningFields(t *testing.T) {
	t.Parallel()

	e, sess, ids := ownStatusEnv(t)
	rec := e.sendWithSession(t, http.MethodGet, sess, "/api/dustpan/v1/me/tokens", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list own tokens = %d, want 200", rec.Code)
	}

	type warningToken struct {
		ID      string          `json:"id"`
		Days    json.RawMessage `json:"expiresInDays"`
		Warning string          `json:"expiryWarning"`
	}
	var page struct {
		Tokens []warningToken `json:"tokens"`
	}
	decodeInto(t, rec.Body.String(), &page)

	byID := make(map[string]warningToken, len(page.Tokens))
	for _, tok := range page.Tokens {
		byID[tok.ID] = tok
	}

	for _, tc := range []struct{ name, days, warning string }{
		{"active", "100", "none"},
		{"expiring", "13", "soon"},
		{"imminent", "2", "imminent"},
		{"expired", "null", "none"},
		{"revoked", "null", "none"},
		{"disabled", "null", "none"},
	} {
		tok := byID[ids[tc.name]]
		if string(tok.Days) != tc.days || tok.Warning != tc.warning {
			t.Errorf(
				"%s: expiresInDays = %s, expiryWarning = %q, want %s and %q",
				tc.name,
				tok.Days,
				tok.Warning,
				tc.days,
				tc.warning,
			)
		}
	}
}

// TestTokenPolicyShowsRotationOverlap proves that the token policy answers the
// rotation overlap in seconds, and that a change cannot set it.
func TestTokenPolicyShowsRotationOverlap(t *testing.T) {
	t.Parallel()

	e := newSignInEnv(t, true)
	sess := e.signIn(t)

	rec := e.sendWithSession(t, http.MethodGet, sess, "/api/server/token-policy", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET token-policy = %d %s, want 200", rec.Code, rec.Body.String())
	}

	var got struct {
		RotationOverlapSeconds *int64 `json:"rotationOverlapSeconds"`
	}

	decodeInto(t, rec.Body.String(), &got)

	want := int64(accesstoken.DefaultRotationOverlap / time.Second)
	if got.RotationOverlapSeconds == nil || *got.RotationOverlapSeconds != want {
		t.Fatalf("token policy = %s, want rotationOverlapSeconds 86400", rec.Body.String())
	}

	for _, body := range []string{`{"rotationOverlapSeconds":1}`, `{"inactivitySeconds":0,"rotationOverlapSeconds":1}`} {
		if rec := e.sendWithSession(t, http.MethodPatch, sess, "/api/server/token-policy", body); rec.Code !=
			http.StatusBadRequest {
			t.Errorf("PATCH token-policy %s = %d %s, want 400", body, rec.Code, rec.Body.String())
		}
	}
}
