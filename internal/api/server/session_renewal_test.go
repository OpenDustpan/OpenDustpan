package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// noRenewal is a session store whose renewal fails with err.
type noRenewal struct {
	session.Store

	err error
	// hangUp, when not nil, ends the request before the renewal fails, as a
	// client does that closes its connection.
	hangUp context.CancelFunc
}

func (s noRenewal) RenewSession(context.Context, session.Session, uint64, session.Digest, audit.Entry) error {
	if s.hangUp != nil {
		s.hangUp()
	}

	return s.err
}

var errRenewalStore = errors.New("the renewal store is down")

// renewalCase is one case of TestRefusedRenewalWritesAnEntry.
type renewalCase struct {
	err     error
	outcome audit.Outcome
	reason  string
	hangUp  bool
}

// TestRefusedRenewalWritesAnEntry proves that a password change whose session
// gets no new cookie succeeds, sets no session cookie, and writes one audit
// entry with the reason. The entry never holds the text of a store error.
func TestRefusedRenewalWritesAnEntry(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]renewalCase{
		"ended":       {session.ErrEnded, audit.OutcomeDenied, session.ErrEnded.Error(), false},
		"generation":  {session.ErrGenerationChanged, audit.OutcomeDenied, session.ErrGenerationChanged.Error(), false},
		"disabled":    {session.ErrPrincipalDisabled, audit.OutcomeDenied, session.ErrPrincipalDisabled.Error(), false},
		"store":       {errRenewalStore, audit.OutcomeFailure, "the store cannot renew the session", false},
		"client gone": {context.Canceled, audit.OutcomeFailure, "the store cannot renew the session", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkRefusedRenewal(t, tc)
		})
	}
}

// checkRefusedRenewal runs one case of TestRefusedRenewalWritesAnEntry.
func checkRefusedRenewal(t *testing.T, tc renewalCase) {
	t.Helper()

	var cancelRequest func()

	var hangUp context.CancelFunc
	if tc.hangUp {
		hangUp = func() {
			if cancelRequest != nil {
				cancelRequest()
			}
		}
	}

	f := newAccessFixtureSignIn(t, func(st *sqlite.Store) auditStore { return st }, nil,
		func(in *apiserver.SignIn, st *sqlite.Store) {
			sessions, err := session.NewSessions(session.SessionsConfig{
				Store: noRenewal{
					Store:  st,
					err:    tc.err,
					hangUp: hangUp,
				},
				Providers:  st,
				Inactivity: nil,
				Now:        nil,
			})
			if err != nil {
				t.Fatalf("sessions: %v", err)
			}

			in.Sessions = sessions
		})

	rec, sess := changeOwnPassword(t, f, func(cancel func()) { cancelRequest = cancel })
	if rec.Code != http.StatusNoContent {
		t.Fatalf("change = %d: %s, want 204", rec.Code, rec.Body)
	}

	for _, c := range rec.Result().Cookies() {
		if c.Name == apiserver.SessionCookie && c.Value != "" {
			t.Fatal("the answer sets a session cookie, want none")
		}
	}

	wantRenewalEntry(t, f, sess, tc.outcome)

	entries := serverEntries(t, f.store)
	for i := range entries {
		if entries[i].Action == session.ActionRenew && entries[i].Reason != tc.reason {
			t.Fatalf("reason = %q, want %q", entries[i].Reason, tc.reason)
		}
	}
}

// changeOwnPassword makes the local user dora, signs in, and changes the
// password in a request with the context ctx. It returns the answer and the
// session from before the change.
func changeOwnPassword(
	t *testing.T, f accessFixture, setCancel func(func()),
) (*httptest.ResponseRecorder, session.Session) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	setCancel(cancel)

	var created struct {
		SetUpCode string `json:"setUpCode"`
	}

	f.asFresh(t, "admin", apiCall{
		method: http.MethodPost, path: "/api/dustpan/v1/local-users",
		body: `{"userName":"dora","displayName":"Dora","reason":"new team member"}`, want: http.StatusCreated,
	}, &created)

	redeemed := publicPost(t, f, "/api/dustpan/v1/local-users/redeem",
		`{"oneTimeCode":"`+created.SetUpCode+`","password":"`+routePassword+`"}`)
	if redeemed.Code != http.StatusNoContent {
		t.Fatalf("redeem = %d: %s", redeemed.Code, redeemed.Body)
	}

	signedIn := publicPost(t, f, "/api/dustpan/v1/sign-in/password",
		`{"userName":"dora","password":"`+routePassword+`"}`)
	if signedIn.Code != http.StatusNoContent {
		t.Fatalf("sign in = %d: %s", signedIn.Code, signedIn.Body)
	}

	cookie := sessionCookieOf(t, signedIn)
	before := storedSession(t, f, cookie)

	read := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/server/session", http.NoBody)
	read.AddCookie(cookie)

	readRec := httptest.NewRecorder()
	f.handler.ServeHTTP(readRec, read)

	var sess struct {
		CSRFToken string `json:"csrfToken"`
	}

	if err := json.Unmarshal(readRec.Body.Bytes(), &sess); err != nil {
		t.Fatalf("session = %d %s: %v", readRec.Code, readRec.Body, err)
	}

	change := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/dustpan/v1/me/password",
		strings.NewReader(`{"currentPassword":"`+routePassword+`","newPassword":"`+routeNewPassword+`"}`))
	change.AddCookie(cookie)
	change.Header.Set(apiserver.CSRFHeader, sess.CSRFToken)
	change.Header.Set("Sec-Fetch-Site", "same-origin")

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, change)

	return rec, before
}
