package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// errNoProviders is the failure of the lookup of a provider.
var errNoProviders = errors.New("the providers do not answer")

// stepMethodOfTest is the sign-in method of each provider of the tests.
func stepMethodOfTest(_ context.Context, id string) (sessionauth.StepMethod, error) {
	switch id {
	case "corp/eu":
		return sessionauth.StepMethodSSO, nil
	case "git":
		return sessionauth.StepMethodOwnFactor, nil
	case "ldap":
		return sessionauth.StepMethodDirectory, nil
	case "down":
		return sessionauth.StepMethodSSO, errNoProviders
	default:
		return sessionauth.StepMethodUnknown, nil
	}
}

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
		{"confirmation, identity provider", "stale", "corp/eu", confirmURL(testJob), goodConfirm, provider},
		{"confirmation, local user", "stale", "local", confirmURL(testJob), goodConfirm, factor},
		{"confirmation, plain OAuth 2.0", "stale", "git", confirmURL(testJob), goodConfirm, factor},
		{"confirmation, directory", "stale", "ldap", confirmURL(testJob), goodConfirm, factor},
		{"confirmation, deleted provider", "stale", "gone", confirmURL(testJob), goodConfirm, factor},
		{"confirmation, providers down", "stale", "down", confirmURL(testJob), goodConfirm, factor},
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

			step := "Sign in again with a passkey."
			if tc.want == provider {
				step = "Sign in again at the identity provider."
			}

			checkStaleStep(t, rec, tc.want, step)
		})
	}
}

// TestStaleApprovalOfAMachineNamesNoSignIn proves that the refusal of a machine at a
// requirement that names it has no sign-in path, because a machine cannot give a step.
func TestStaleApprovalOfAMachineNamesNoSignIn(t *testing.T) {
	t.Parallel()

	window := gate.FreshAuth{Set: true, Seconds: int(requestWindow / time.Second)}

	for _, tc := range []struct {
		name    string
		op      job.Operation
		fresh   gate.FreshAuth
		refusal error
		text    string
	}{
		{"window of a requirement", job.OperationApply, window, nil, "gate-a"},
		{"window, the service alone", job.OperationApply, gate.NoFreshAuth(), errMachineWindow, "gate-a"},
		{"destroy", job.OperationDestroy, gate.NoFreshAuth(), nil, "Sign in again with a passkey"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			proof := proofCase{name: "token", method: sessionauth.SignInPasskey, age: time.Hour, want: ""}
			req, v, checker := signedVerdictOf(t, proof, "corp/eu", approvalsURL(testJob), goodApprove)

			r := proofRig(t, nil, identity.KindPerson, func(cfg *jobsapi.Config) {
				cfg.Jobs = newFakeJobs(machineJob(t, tc.op, machineGate("gate-a", tc.fresh, "prn-1")))
				cfg.Sessions, cfg.Now = checker, v.Now
			})
			r.svc.err = tc.refusal

			rec := httptest.NewRecorder()
			r.h.ServeHTTP(rec, req)

			checkStaleStep(t, rec, "", tc.text)
		})
	}
}

// errMachineWindow is the refusal of the service for a machine at a window.
var errMachineWindow = fmt.Errorf("%w: %w: gate-a", job.ErrAuthStale, job.ErrMachineWindow)

// checkStaleStep checks that rec refuses a missing fresh step with the sign-in
// path want, and that its message names the step.
func checkStaleStep(t *testing.T, rec *httptest.ResponseRecorder, want, step string) {
	t.Helper()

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

	if got.Reauthenticate != want {
		t.Errorf("reauthenticate = %q, want %q", got.Reauthenticate, want)
	}

	if !strings.Contains(got.Message, step) {
		t.Errorf("message = %q, want the step %q", got.Message, step)
	}

	if strings.ContainsAny(got.Message, "{}") {
		t.Errorf("the message holds a path template: %s", got.Message)
	}
}

// TestStaleApprovalOfTheServiceNamesTheSignIn proves that the refusal names the
// passkey sign-in also when only the job service refuses the step.
func TestStaleApprovalOfTheServiceNamesTheSignIn(t *testing.T) {
	t.Parallel()

	proof := proofCase{name: "fresh", method: sessionauth.SignInPasskey, age: time.Minute, want: ""}
	req, v, checker := signedVerdictOf(t, proof, "corp/eu", approvalsURL(testJob), goodApprove)

	r := proofRig(t, nil, identity.KindPerson, func(cfg *jobsapi.Config) { cfg.Sessions, cfg.Now = checker, v.Now })
	r.svc.err = job.ErrAuthStale

	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, req)

	if len(r.svc.called()) != 1 || rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), `"reauthenticate":"/api/dustpan/v1/sign-in/passkey/begin"`) {
		t.Fatalf("answer = %d %s after %d calls, want 403 with the passkey sign-in after one call",
			rec.Code, rec.Body.String(), len(r.svc.called()))
	}
}
