package jobs_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestStaleVerdictNamesTheSignIn proves that the refusal of a verdict with an
// old step names a sign-in that gives a step that the route accepts, and that a
// request with an access token gets no path.
func TestStaleVerdictNamesTheSignIn(t *testing.T) {
	t.Parallel()

	const (
		factor   = "/api/dustpan/v1/sign-in/passkey/begin"
		provider = "/api/server/sign-in/corp%2Feu?fresh=1"
	)

	for _, tc := range []struct {
		name       string
		credential string
		provider   string
		url        string
		body       string
		want       string
	}{
		{"approval, identity provider", "stale", "corp/eu", approvalsURL(testJob), goodApprove, factor},
		{"approval, local user", "stale", "local", approvalsURL(testJob), goodApprove, factor},
		{"approval, access token", "token", "corp/eu", approvalsURL(testJob), goodApprove, ""},
		{"confirmation, identity provider", "stale", "corp/eu", confirmURL(testJob), goodConfirm, provider},
		{"confirmation, local user", "stale", "local", confirmURL(testJob), goodConfirm, factor},
		{"confirmation, access token", "token", "corp/eu", confirmURL(testJob), goodConfirm, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			proof := proofCase{name: tc.credential, method: sessionauth.SignInPasskey, age: time.Hour, want: ""}
			req, v, checker := signedVerdictOf(t, proof, tc.provider, tc.url, tc.body)

			svc := newActionsRig(t).svc
			svc.err = job.ErrAuthStale

			r := proofRig(t, nil, identity.KindPerson, func(cfg *jobsapi.Config) {
				cfg.Starter, cfg.Sessions, cfg.Now = svc, checker, v.Now
			})
			rec := httptest.NewRecorder()
			r.h.ServeHTTP(rec, req)

			var got struct {
				Message        string `json:"message"`
				ErrorCode      string `json:"errorCode"`
				Reauthenticate string `json:"reauthenticate"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode the refusal: %v", err)
			}

			if rec.Code != http.StatusForbidden || got.ErrorCode != errcode.MFAFreshStepRequired {
				t.Fatalf("answer = %d %s, want 403 with %s", rec.Code, rec.Body.String(), errcode.MFAFreshStepRequired)
			}

			if got.Reauthenticate != tc.want {
				t.Errorf("reauthenticate = %q, want %q", got.Reauthenticate, tc.want)
			}

			if strings.ContainsAny(got.Message, "{}") {
				t.Errorf("the message holds a path template: %s", got.Message)
			}
		})
	}
}
