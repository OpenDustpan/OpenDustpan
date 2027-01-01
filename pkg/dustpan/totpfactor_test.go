package dustpan_test

import (
	"encoding/base32"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/totp"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/mfa"
)

// issueEnrollmentCode stores an enrollment code for alice and returns its text.
func (s mfaServer) issueEnrollmentCode(t *testing.T) string {
	t.Helper()

	text, at := strings.Repeat("A", 26), mfaNow()
	code := mfa.EnrollmentCode{
		CreatedAt: at, ExpiresAt: at.Add(mfa.DefaultEnrollmentCodeLife), ID: "enc-test", PersonID: s.person,
		CreatedBy: "prn-admin", Reason: "new laptop",
	}

	err := s.st.IssueEnrollmentCode(t.Context(), code, mfa.DigestOf([]byte(text)),
		func(mfa.EnrollmentCode) audit.Entry { return s.entry(audit.OutcomeSuccess) }, &mfa.EnrollmentEntries{
			Success: s.entry(audit.OutcomeSuccess), Denial: s.entry(audit.OutcomeDenied),
		})
	if err != nil {
		t.Fatalf("issue the enrollment code: %v", err)
	}

	return text
}

// totpRoute is a request on the factor routes.
func totpRoute(path, body string) stepRoute {
	return stepRoute{name: path, path: "/api/dustpan/v1/me/factors/totp/" + path, body: body, limited: false}
}

// TestEnrollTOTPThenSignIn drives the add of an authenticator app on a started
// server with built-in MFA on, no identity provider and no factor required.
// There, a new password sign-in of a person with no factor is a fresh step, so
// a browser that sends both of its cookies starts an enroll. The session cookie
// alone holds no step and needs an enrollment code. The session of the confirm
// has no fresh step. The next sign-in needs a code of the app, and gives the
// step.
func TestEnrollTOTPThenSignIn(t *testing.T) {
	t.Parallel()

	s := newMFAServer(t)

	off := s.password(t)
	wantAnswer(t, "password while MFA is off", off, http.StatusNoContent, "")
	wantAnswer(t, "enroll while MFA is off", s.step(t, off, totpRoute("enroll", `{}`)), http.StatusConflict, "mfa.off")

	s.set(t, `{"mfa.enabled":true}`)

	signedIn := s.password(t)
	wantAnswer(t, "password with no factor", signedIn, http.StatusNoContent, "")
	wantAnswer(t, "enroll after a new password sign-in", s.step(t, signedIn, totpRoute("enroll", `{}`)),
		http.StatusCreated, "")

	const enroll = "/api/dustpan/v1/me/factors/totp/enroll"

	cookie := sessionOf(t, signedIn)
	caller := withCookie(cookie, s.readSession(t, cookie).csrf)
	wantAnswer(t, "enroll with the session cookie alone", s.do(t, http.MethodPost, enroll, `{}`, caller),
		http.StatusForbidden, "mfa.fresh-step-required")

	enrolled := s.do(t, http.MethodPost, enroll, `{"enrollmentCode":"`+s.issueEnrollmentCode(t)+`"}`, caller)
	wantAnswer(t, "enroll with the code", enrolled, http.StatusCreated, "")

	var factor struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(enrolled.Body.Bytes(), &factor); err != nil {
		t.Fatalf("decode the factor: %v", err)
	}

	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(factor.Secret)
	if err != nil {
		t.Fatalf("the secret is not base32: %v", err)
	}

	step := totp.StepOf(mfaNow())

	confirmed := s.step(t, signedIn, totpRoute(factor.ID+"/confirm", `{"code":"`+totp.Code(key, step)+`"}`))
	wantAnswer(t, "confirm", confirmed, http.StatusNoContent, "")

	old := s.do(t, http.MethodGet, "/api/server/session", "", withCookie(cookie, ""))
	wantAnswer(t, "the session before the confirm", old, http.StatusUnauthorized, "auth.unauthenticated")

	wantAnswer(t, "a change in the session of the confirm", s.step(t, confirmed, totpRoute("enroll", `{}`)),
		http.StatusForbidden, "mfa.fresh-step-required")

	before := s.denials(t)
	s.wantRefused(t, "the code of the confirm again",
		s.factor(t, s.pending(t, "password"), totpBody(totp.Code(key, step)), nil), before)

	next := s.factor(t, s.pending(t, "password again"), totpBody(totp.Code(key, step+1)), nil)
	s.wantSession(t, "the next code", next)
	wantAnswer(t, "a change after the sign-in with the app", s.step(t, next, totpRoute("enroll", `{}`)),
		http.StatusCreated, "")
}

// TestPasswordAloneAddsNoFactorWhenOneIsNeeded proves that a person with no
// factor gets no session from the password, and so adds no factor, when the
// installation has an identity provider or needs a factor of each person.
func TestPasswordAloneAddsNoFactorWhenOneIsNeeded(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		settings string
		patch    string
		options  []dustpan.Option
	}{
		"identity provider": {
			`{"mfa.enabled":true}`, `{"signIn.localPassword.enabled":"true"}`,
			[]dustpan.Option{dustpan.WithOIDCProvider(oidcProvider("corp")), dustpan.AllowMFALockout()},
		},
		"required for all": {
			`{"mfa.enabled":true,"mfa.requireForAll":true}`, "",
			[]dustpan.Option{dustpan.AllowMFALockout()},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newMFAServerWith(t, tc.patch, tc.options...)
			s.set(t, tc.settings)

			body := `{"enrollmentCode":"` + s.issueEnrollmentCode(t) + `"}`

			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
				"/api/dustpan/v1/me/factors/totp/enroll", strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", localPublicURL)
			r.Header.Set("Cookie", pendingCookie+"="+s.pending(t, name))

			rec := httptest.NewRecorder()
			s.handler.ServeHTTP(rec, r)
			wantAnswer(t, "enroll with the pending cookie", rec, http.StatusUnauthorized, "auth.unauthenticated")

			if _, err := s.st.EnrollmentCodeOf(t.Context(), s.person); err != nil {
				t.Errorf("the refusal spent the code: %v", err)
			}
		})
	}
}
