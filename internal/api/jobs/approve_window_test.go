package jobs_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// requestWindow is the window of the gate of the tests.
const requestWindow = 5 * time.Minute

// windowJob returns an apply job that waits for approval, with one gate for
// each window.
func windowJob(t *testing.T, windows ...gate.FreshAuth) job.Job {
	t.Helper()

	j := runningJob(t, testJob)
	j.Spec.Operation = job.OperationApply
	j.State = job.StateAwaitingApproval
	j.StartedBy = "bo"
	j.Phases[j.Current].Gates = nil

	for i, w := range windows {
		j.Phases[j.Current].Gates = append(j.Phases[j.Current].Gates, job.Gate{
			Type: job.GateApproval, Name: "gate-" + string(rune('a'+i)), Approvals: 1, Groups: nil, GroupIDs: nil,
			Users: nil, UserIDs: nil, UnitOwners: false, Scope: gate.Scope{}, AllowSelf: false, FreshAuth: w,
			Timeout: 0, BindPlan: false,
		})
	}

	return j
}

// TestApproveChecksTheWindowAtTheHandler proves that the handler alone refuses
// a step that meets no window: the service of the test accepts everything.
func TestApproveChecksTheWindowAtTheHandler(t *testing.T) {
	t.Parallel()

	window := gate.FreshAuth{Set: true, Seconds: int(requestWindow / time.Second)}
	one := []gate.FreshAuth{window}

	const mfa, sso = sessionauth.SignInPasswordMFA, sessionauth.SignInSSO

	for _, tc := range []struct {
		proof   proofCase
		windows []gate.FreshAuth
		on      bool
		ok      bool
	}{
		{proofCase{"MFA in the window", mfa, time.Minute, ""}, one, true, true},
		{proofCase{"SSO in the window", sso, time.Minute, ""}, one, true, true},
		{proofCase{"at the limit", mfa, requestWindow, ""}, one, true, true},
		{proofCase{"over the limit", mfa, requestWindow + time.Second, ""}, one, true, false},
		{proofCase{"password", sessionauth.SignInPassword, time.Minute, ""}, one, true, false},
		{proofCase{"token", mfa, time.Minute, ""}, one, true, false},
		{proofCase{"forged", mfa, time.Minute, ""}, one, true, false},
		{proofCase{"future", mfa, -time.Minute, ""}, one, true, false},
		{
			proofCase{"over the limit with an open gate", mfa, 2 * requestWindow, ""},
			[]gate.FreshAuth{window, gate.NoFreshAuth()},
			true, true,
		},
		{proofCase{"setting off", sessionauth.SignInPassword, time.Minute, ""}, one, false, true},
	} {
		t.Run(tc.proof.name, func(t *testing.T) {
			t.Parallel()

			req, v, checker := signedVerdict(t, tc.proof, approvalsURL(testJob), goodApprove)
			policy := freshstep.PolicyFunc(func(context.Context) bool { return tc.on })
			r := proofRig(t, policy, identity.KindPerson, func(cfg *jobsapi.Config) {
				cfg.Sessions, cfg.Now = checker, v.Now
				cfg.Jobs = newFakeJobs(windowJob(t, tc.windows...))
			})

			rec := httptest.NewRecorder()
			r.h.ServeHTTP(rec, req)

			if tc.ok {
				if rec.Code != http.StatusCreated || len(r.svc.called()) != 1 {
					t.Fatalf("status %d with %d service calls, want 201 and one", rec.Code, len(r.svc.called()))
				}

				return
			}

			checkWindowRefusal(t, r, rec)
		})
	}
}

// checkWindowRefusal checks the answer and the audit entry of a refusal that
// never reached the service.
func checkWindowRefusal(t *testing.T, r *approveRig, rec *httptest.ResponseRecorder) {
	t.Helper()

	if rec.Code != http.StatusForbidden || len(r.svc.called()) != 0 {
		t.Fatalf("status %d with %d service calls, want 403 and none", rec.Code, len(r.svc.called()))
	}

	errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, rec.Code, rec.Body.Bytes(),
		errcodetest.Want{Code: errcode.MFAFreshStepRequired, Args: nil, RequestBody: nil})

	if body := rec.Body.String(); !strings.Contains(body, "freshAuthSeconds") || strings.Contains(body, "Destroy") {
		t.Fatalf("answer = %s, want the message of a window", body)
	}

	if len(r.entries.entries) != 1 {
		t.Fatalf("entries = %d, want one denial", len(r.entries.entries))
	}

	e := r.entries.entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Action != string(identity.ActionJobApprove) || e.Subject != "ada" ||
		!strings.Contains(e.Reason, "does not meet the window of a requirement") {
		t.Fatalf("entry = %+v, want the denial of the window", e)
	}
}

// TestApproveMapsTheWindowRefusalOfTheService proves that a window refusal of
// the service gets the message of a window, and not the one of a destroy.
func TestApproveMapsTheWindowRefusalOfTheService(t *testing.T) {
	t.Parallel()

	r := newApproveRig(t, holdsApprove()...)
	r.svc.err = stepWindowError{}

	rec := r.send(t, testJob, goodApprove)

	r.svc.calls = nil
	checkWindowRefusal(t, r, rec)
}

// stepWindowError wraps both sentinels, as the service does.
type stepWindowError struct{}

func (stepWindowError) Error() string { return "stale step" }

func (stepWindowError) Unwrap() []error { return []error{job.ErrAuthStale, job.ErrStepWindow} }

// TestGetJobShowsTheWindowOfEachGate proves that the answer shows the stored
// window, and whether the installation enforces it.
func TestGetJobShowsTheWindowOfEachGate(t *testing.T) {
	t.Parallel()

	for _, on := range []bool{true, false} {
		policy := freshstep.PolicyFunc(func(context.Context) bool { return on })
		r := proofRig(t, policy, identity.KindPerson, func(cfg *jobsapi.Config) {
			cfg.Jobs = newFakeJobs(windowJob(t, gate.FreshAuth{Set: true, Seconds: 300}, gate.NoFreshAuth()))
		})
		rec := serve(t, r.h, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

		var doc gatesDoc
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("status %d: %v", rec.Code, err)
		}

		gates := doc.Phases[1].Gates
		if len(gates) != 2 || gates[0].FreshAuthSeconds == nil || *gates[0].FreshAuthSeconds != 300 ||
			gates[0].FreshAuthEnforced == nil || *gates[0].FreshAuthEnforced != on {
			t.Fatalf("setting %t: %s, want the window of 300 s", on, rec.Body.String())
		}

		if gates[1].FreshAuthSeconds != nil || gates[1].FreshAuthEnforced == nil || *gates[1].FreshAuthEnforced {
			t.Fatalf("setting %t: %s, want no window on the second gate", on, rec.Body.String())
		}
	}
}

// TestApproveAsksAStepOnlyWhenItHelps checks the window at the handler for a
// caller that the service would not refuse, and for a rejection, which needs
// no step. The service of the test accepts everything.
func TestApproveAsksAStepOnlyWhenItHelps(t *testing.T) {
	t.Parallel()

	starter := func(j *job.Job) {
		j.StartedBy = "ada"
		j.Phases[j.Current].Gates[0].AllowSelf = true
	}
	confirmed := func(j *job.Job) {
		var ap job.Approval
		ap.Subject, ap.Verdict, ap.Gate = "ada", job.VerdictApprove, job.GateConfirmation
		j.Phases[j.Current].Approvals = []job.Approval{ap}
	}

	for _, tc := range []struct {
		name string
		edit func(*job.Job)
		body string
		ok   bool
	}{
		{"starter with allowSelf", starter, goodApprove, false},
		{"person who confirmed", confirmed, goodApprove, false},
		{"rejection", func(*job.Job) {}, `{"verdict":"reject"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			proof := proofCase{"password", sessionauth.SignInPassword, time.Minute, ""}
			req, v, checker := signedVerdict(t, proof, approvalsURL(testJob), tc.body)
			policy := freshstep.PolicyFunc(func(context.Context) bool { return true })
			r := proofRig(t, policy, identity.KindPerson, func(cfg *jobsapi.Config) {
				j := windowJob(t, gate.FreshAuth{Set: true, Seconds: int(requestWindow / time.Second)})
				tc.edit(&j)
				cfg.Sessions, cfg.Now, cfg.Jobs = checker, v.Now, newFakeJobs(j)
				cfg.Authorizer = newAuthorizer(
					append(holdsApprove(), string(job.ActionJobCancel)+" opentofu:acme/net")...,
				)
			})

			rec := httptest.NewRecorder()
			r.h.ServeHTTP(rec, req)

			if !tc.ok {
				checkWindowRefusal(t, r, rec)

				return
			}

			if len(r.svc.called()) != 1 {
				t.Fatalf("%d service calls, answer %d %s, want one call", len(r.svc.called()), rec.Code,
					rec.Body.String())
			}
		})
	}
}

// TestApproveNamesTheRealRefusal checks that a step that no gate accepts never
// hides a refusal that a new step does not change.
func TestApproveNamesTheRealRefusal(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		edit func(*job.Job)
		err  error
		code string
	}{
		{"starter", func(j *job.Job) { j.StartedBy = "ada" }, job.ErrSelfApproval, errcode.JobSelfApproval},
		{"second approval", func(j *job.Job) {
			var ap job.Approval
			ap.Subject, ap.Verdict = "ada", job.VerdictApprove
			j.Phases[j.Current].Approvals = []job.Approval{ap}
		}, job.ErrAlreadyApproved, errcode.JobAlreadyApproved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			proof := proofCase{"password", sessionauth.SignInPassword, time.Minute, ""}
			req, v, checker := signedVerdict(t, proof, approvalsURL(testJob), goodApprove)
			policy := freshstep.PolicyFunc(func(context.Context) bool { return true })
			r := proofRig(t, policy, identity.KindPerson, func(cfg *jobsapi.Config) {
				j := windowJob(t, gate.FreshAuth{Set: true, Seconds: int(requestWindow / time.Second)})
				tc.edit(&j)
				cfg.Sessions, cfg.Now, cfg.Jobs = checker, v.Now, newFakeJobs(j)
			})
			r.svc.err = tc.err

			rec := httptest.NewRecorder()
			r.h.ServeHTTP(rec, req)

			if len(r.svc.called()) != 1 || !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("%d service calls, answer %d %s, want the code %s", len(r.svc.called()), rec.Code,
					rec.Body.String(), tc.code)
			}
		})
	}
}

// TestWindowRefusalNamesTheSignIn proves that the refusal of a step older than the
// window of a requirement names a sign-in that gives a step that the route accepts.
// The approval of a destroy counts only a factor, so it never names the provider.
func TestWindowRefusalNamesTheSignIn(t *testing.T) {
	t.Parallel()

	const (
		factor   = "/api/dustpan/v1/sign-in/passkey/begin"
		provider = "/api/server/sign-in/corp%2Feu?fresh=1"
	)

	for _, tc := range []struct {
		name       string
		credential string
		provider   string
		op         job.Operation
		want       string
	}{
		{"identity provider", "stale", "corp/eu", job.OperationApply, provider},
		{"local user", "stale", "local", job.OperationApply, factor},
		{"providers down", "stale", "down", job.OperationApply, factor},
		{"access token", "token", "corp/eu", job.OperationApply, ""},
		{"destroy, identity provider", "stale", "corp/eu", job.OperationDestroy, factor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			proof := proofCase{name: tc.credential, method: sessionauth.SignInPasskey, age: time.Hour, want: ""}
			req, v, checker := signedVerdictOf(t, proof, tc.provider, approvalsURL(testJob), goodApprove)

			svc := newActionsRig(t).svc
			svc.err = stepWindowError{}

			r := proofRig(t, nil, identity.KindPerson, func(cfg *jobsapi.Config) {
				j := windowJob(t, gate.FreshAuth{Set: true, Seconds: int(requestWindow / time.Second)})
				j.Spec.Operation = tc.op
				cfg.Starter, cfg.Sessions, cfg.Now, cfg.Jobs = svc, checker, v.Now, newFakeJobs(j)
			})
			rec := httptest.NewRecorder()
			r.h.ServeHTTP(rec, req)

			step := "Sign in again with a passkey"
			if tc.want == provider {
				step = "Sign in again at the identity provider"
			}

			checkStaleStep(t, rec, tc.want, step)
		})
	}
}
