package server_test

import (
	"context"
	"encoding/base32"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/totp"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
)

// aliceID is the principal ID of the person alice.
const aliceID = "prn-alice"

const totpTarget = "/api/dustpan/v1/me/factors/totp/"

// totpNow is the fixed time of the enrollment of a TOTP factor.
func totpNow() time.Time { return time.Date(2026, time.November, 1, 12, 0, 0, 0, time.UTC) }

// totpDoc is the answer of an enroll.
type totpDoc struct {
	ID        string `json:"id"`
	Secret    string `json:"secret"`
	URI       string `json:"uri"`
	ExpiresAt string `json:"expiresAt"`
}

// newTOTPFactorFixture returns a handler with the enrollment codes and the TOTP
// enrollment over its store.
func newTOTPFactorFixture(t *testing.T) accessFixture {
	t.Helper()

	on := new(atomic.Bool)
	on.Store(true)

	return newTOTPFactorFixtureWith(t, on)
}

// mfaSwitch is a policy source that turns built-in MFA on and off.
type mfaSwitch struct{ on *atomic.Bool }

func (s mfaSwitch) Policy(context.Context) (mfa.Policy, error) {
	p := mfa.DefaultPolicy()
	p.Enabled = s.on.Load()

	return p, nil
}

func newTOTPFactorFixtureWith(t *testing.T, on *atomic.Bool) accessFixture {
	t.Helper()

	return newEnrollmentCodeFixtureWith(t, func(in *apiserver.SignIn, st *sqlite.Store, codes *mfasvc.EnrollmentCodes) {
		secrets, err := secret.NewInstallationSecrets(secret.InstallationConfig{
			Keys: st, Wrapper: sessionkeytest.NewRingHarness(t).Wrapper, Now: totpNow,
		})
		if err != nil {
			t.Fatalf("secrets: %v", err)
		}

		sealer, err := totp.New(secrets)
		if err != nil {
			t.Fatalf("codes: %v", err)
		}

		svc, err := mfasvc.NewTOTPEnrollment(mfasvc.TOTPEnrollmentConfig{
			TOTP: st, Passkeys: st, Persons: st, Codes: sealer, Policy: mfaSwitch{on: on}, Enrollment: codes,
			Audit: st, Locks: st, Now: totpNow, Log: nil,
		})
		if err != nil {
			t.Fatalf("TOTP enrollment: %v", err)
		}

		in.TOTPEnrollment = svc
	})
}

// appCode returns the code that the app of the person shows now.
func appCode(t *testing.T, doc totpDoc) string {
	t.Helper()

	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(doc.Secret)
	if err != nil {
		t.Fatalf("the secret is not base32: %v", err)
	}

	return totp.Code(raw, totp.StepOf(totpNow()))
}

// enrollTOTP enrolls a pending factor with the body.
func enrollTOTP(t *testing.T, c passkeyClient, body string) totpDoc {
	t.Helper()

	rec := c.do(http.MethodPost, totpTarget+"enroll", []byte(body))
	expectPasskeyStatus(t, rec, http.StatusCreated)

	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}

	var doc totpDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode the factor: %v", err)
	}

	return doc
}

// oldSignIn is the time of a sign-in that is no fresh step.
func (f accessFixture) oldSignIn() time.Time {
	return f.sessions.Now().Add(-(session.DefaultFreshAuth + time.Minute))
}

// TestTOTPFactorFirstEnrollment covers a person with no factor and no fresh
// step: the enrollment code gives the secret, the first code makes the factor
// active, the other sign-ins end, and the browser of the change stays signed in.
func TestTOTPFactorFirstEnrollment(t *testing.T) {
	t.Parallel()

	f := newTOTPFactorFixture(t)
	own := f.passkeyClientOf(t, "alice", f.oldSignIn())
	other := f.passkeyClientOf(t, "alice", f.oldSignIn())

	wantFreshRefusal(t, "no proof", own.do(http.MethodPost, totpTarget+"enroll", []byte(`{}`)))

	// The first request of the admin makes its principal.
	createRouteLocalUser(t, f)

	issued := f.freshPasskeyClient(t, "admin").do(http.MethodPost, enrollmentCodesTarget(aliceID), []byte(issueReason))
	expectPasskeyStatus(t, issued, http.StatusCreated)

	code := decodeEnrollmentCode(t, issued.Body.Bytes()).Code
	doc := enrollTOTP(t, own, `{"enrollmentCode":"`+code+`"}`)

	uri, err := url.Parse(doc.URI)
	if err != nil || uri.Scheme != "otpauth" || uri.Host != "totp" || uri.Query().Get("secret") != doc.Secret {
		t.Errorf("URI = %q, %v; want an otpauth URI with the secret", doc.URI, err)
	}

	confirmed := own.do(http.MethodPost, totpTarget+doc.ID+"/confirm", []byte(`{"code":"`+appCode(t, doc)+`"}`))
	expectPasskeyStatus(t, confirmed, http.StatusNoContent)

	if _, err = f.store.TOTP(t.Context(), aliceID); err != nil {
		t.Errorf("active factor: %v", err)
	}

	if len(confirmed.Result().Cookies()) == 0 {
		t.Error("the browser of the change got no new session")
	}

	for who, c := range map[string]passkeyClient{"the old cookie": own, "the other sign-in": other} {
		if rec := c.do(http.MethodPost, totpTarget+"enroll", []byte(`{}`)); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s = %d, want 401", who, rec.Code)
		}
	}
}

// TestTOTPFactorRefusals sends hostile requests to the two routes. Each one
// changes no factor and writes one denial entry.
func TestTOTPFactorRefusals(t *testing.T) {
	t.Parallel()

	f := newTOTPFactorFixture(t)
	own := f.freshPasskeyClient(t, "alice")
	doc := enrollTOTP(t, own, `{}`)
	confirm := totpTarget + doc.ID + "/confirm"

	rows := []struct {
		name, target, body string
		status             int
	}{
		{"no body", totpTarget + "enroll", "", http.StatusBadRequest},
		{"unknown field", totpTarget + "enroll", `{"person":"prn-x"}`, http.StatusBadRequest},
		{"second value", totpTarget + "enroll", `{}{}`, http.StatusBadRequest},
		{
			"large body", totpTarget + "enroll", `{"enrollmentCode":"` + strings.Repeat("A", 1<<12) + `"}`,
			http.StatusRequestEntityTooLarge,
		},
		{"code as a number", confirm, `{"code":123456}`, http.StatusBadRequest},
		{"no code", confirm, `{}`, http.StatusForbidden},
		{"short code", confirm, `{"code":"123"}`, http.StatusForbidden},
		// The service never sees this ID: the answer comes before the read of the
		// body, which is not valid.
		{"hostile ID and no JSON", totpTarget + "tot-a%0d%0aX/confirm", `x`, http.StatusForbidden},
		{"another factor", totpTarget + "tot-x/confirm", `{"code":"` + appCode(t, doc) + `"}`, http.StatusForbidden},
		{
			"hostile ID", totpTarget + "tot-a%0d%0aX/confirm", `{"code":"` + appCode(t, doc) + `"}`,
			http.StatusForbidden,
		},
	}

	for i, tc := range rows {
		rec := own.do(http.MethodPost, tc.target, []byte(tc.body))
		if rec.Code != tc.status {
			t.Errorf("%s = %d %s, want %d", tc.name, rec.Code, rec.Body.String(), tc.status)
		}

		if got := countOf(serverActions(t, f.store, audit.OutcomeDenied), mfasvc.ActionTOTPRefused); got != i+1 {
			t.Fatalf("%s: denial entries = %d, want %d", tc.name, got, i+1)
		}
	}

	if _, err := f.store.TOTP(t.Context(), aliceID); err == nil {
		t.Error("a refused confirm made a factor active")
	}
}

// TestTOTPFactorNeedsASession proves that an access token adds no factor.
func TestTOTPFactorNeedsASession(t *testing.T) {
	t.Parallel()

	f := newTOTPFactorFixture(t)

	for _, target := range []string{totpTarget + "enroll", totpTarget + "tot-x/confirm"} {
		rec := f.asToken(t, "alice", http.MethodPost, target, []byte(`{"code":"123456"}`))
		if doc := expectPasskeyStatus(t, rec, http.StatusForbidden); doc.ErrorCode != "mfa.session-required" {
			t.Errorf("%s with a token = %q, want mfa.session-required", target, doc.ErrorCode)
		}
	}
}

// TestTOTPFactorNeedsBuiltInMFA proves that no factor starts or becomes active
// while built-in MFA is off, and that the answer names the setting.
func TestTOTPFactorNeedsBuiltInMFA(t *testing.T) {
	t.Parallel()

	on := new(atomic.Bool)
	on.Store(true)

	f := newTOTPFactorFixtureWith(t, on)
	own := f.freshPasskeyClient(t, "alice")
	doc := enrollTOTP(t, own, `{}`)

	on.Store(false)

	for target, body := range map[string]string{
		totpTarget + "enroll": `{}`, totpTarget + doc.ID + "/confirm": `{"code":"` + appCode(t, doc) + `"}`,
	} {
		rec := own.do(http.MethodPost, target, []byte(body))
		if got := expectPasskeyStatus(t, rec, http.StatusConflict); got.ErrorCode != "mfa.off" {
			t.Errorf("%s = %q, want mfa.off", target, got.ErrorCode)
		}
	}

	if _, err := f.store.TOTP(t.Context(), aliceID); err == nil {
		t.Error("a confirm made a factor active while built-in MFA is off")
	}

	if got := countOf(serverActions(t, f.store, audit.OutcomeDenied), mfasvc.ActionTOTPRefused); got != 2 {
		t.Errorf("denial entries = %d, want 2", got)
	}
}
