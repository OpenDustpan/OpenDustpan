package dustpan_test

import (
	"encoding/base32"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/totp"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
)

// issueEnrollmentCode stores an enrollment code for alice and returns its text.
func (s mfaServer) issueEnrollmentCode(t *testing.T) string {
	t.Helper()

	text, at := strings.Repeat("A", 26), time.Now().UTC().Truncate(time.Millisecond)
	code := mfa.EnrollmentCode{
		CreatedAt: at, ExpiresAt: at.Add(mfa.DefaultEnrollmentCodeLife), ID: "enc-test", PersonID: s.person,
		CreatedBy: "prn-admin", Reason: "new laptop",
	}

	err := s.st.IssueEnrollmentCode(t.Context(), code, mfa.DigestOf([]byte(text)),
		func(mfa.EnrollmentCode) audit.Entry { return s.entry(audit.OutcomeSuccess) },
		s.entry(audit.OutcomeSuccess), s.entry(audit.OutcomeDenied))
	if err != nil {
		t.Fatalf("issue the enrollment code: %v", err)
	}

	return text
}

// TestEnrollTOTPThenSignIn drives the add of an authenticator app on a started
// server with an identity provider. The session of a password alone enrolls
// nothing. With an enrollment code the person adds the app, stays signed in,
// and then needs a code of the app at the sign-in.
func TestEnrollTOTPThenSignIn(t *testing.T) {
	t.Parallel()

	const target = "/api/dustpan/v1/me/factors/totp/"

	s := newMFAServer(t)

	signedIn := s.password(t)
	wantAnswer(t, "password while MFA is off", signedIn, http.StatusNoContent, "")

	cookie := sessionOf(t, signedIn)
	caller := withCookie(cookie, s.readSession(t, cookie).csrf)

	refused := s.do(t, http.MethodPost, target+"enroll", `{}`, caller)
	wantAnswer(t, "enroll with the session alone", refused, http.StatusForbidden, "mfa.fresh-step-required")

	enrolled := s.do(t, http.MethodPost, target+"enroll",
		`{"enrollmentCode":"`+s.issueEnrollmentCode(t)+`"}`, caller)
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

	step := totp.StepOf(time.Now())
	used := `{"code":"` + totp.Code(key, step) + `"}`

	confirmed := s.do(t, http.MethodPost, target+factor.ID+"/confirm", used, caller)
	wantAnswer(t, "confirm", confirmed, http.StatusNoContent, "")

	// The browser of the confirm has a new session, and the old one ended.
	s.readSession(t, sessionOf(t, confirmed))

	old := s.do(t, http.MethodGet, "/api/server/session", "", withCookie(cookie, ""))
	wantAnswer(t, "the session before the confirm", old, http.StatusUnauthorized, "auth.unauthenticated")

	s.set(t, `{"mfa.enabled":true}`)

	before := s.denials(t)
	s.wantRefused(t, "the code of the confirm again",
		s.factor(t, s.pending(t, "password"), `{"method":"totp","code":"`+totp.Code(key, step)+`"}`, nil), before)
	s.wantSession(t, "the next code",
		s.factor(t, s.pending(t, "password again"), `{"method":"totp","code":"`+totp.Code(key, step+1)+`"}`, nil))
}
