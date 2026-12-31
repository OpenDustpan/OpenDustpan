package jobs_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// credentialAuthenticator accepts the test token and answers a principal with
// one kind and one credential.
type credentialAuthenticator struct {
	kind       identity.Kind
	credential identity.Credential
}

func (a credentialAuthenticator) AuthenticateToken(ctx context.Context, token string) (identity.Principal, error) {
	p, err := tokenAuthenticator{}.AuthenticateToken(ctx, token)
	if err != nil {
		return identity.Principal{}, err
	}

	p.Kind, p.Credential = a.kind, a.credential

	return p, nil
}

// brokenIDs is a reader of principal IDs that fails.
type brokenIDs struct{}

func (brokenIDs) IDOf(context.Context, string) (string, error) { return "", errDriver }

// machineRow is one approval by a request with a token.
type machineRow struct {
	name       string
	kind       identity.Kind
	credential identity.Credential
	gates      []job.Gate
	edit       func(*jobsapi.Config, *job.Job)
	code       string
	reason     string
}

func machineRows() []machineRow {
	const (
		service, token = identity.KindService, identity.CredentialAccessToken
		notNamed       = "names the machine by its stable ID"
		noApprover     = "this credential cannot approve a job"
	)

	none, window := gate.NoFreshAuth(), gate.FreshAuth{Set: true, Seconds: 300}
	keep := func(*jobsapi.Config, *job.Job) {}
	named := []job.Gate{machineGate("default", none, "prn-1")}
	users := machineGate("default", none)
	users.Users, users.UserIDs = []string{"ada"}, []string{"prn-1"}
	groups := machineGate("default", none)
	groups.Groups, groups.GroupIDs = []string{"ops"}, []string{"grp-1"}
	humans := machineGate("default", none, "prn-1")
	humans.HumansOnly = true
	self := machineGate("default", none, "prn-1")
	self.AllowSelf = true

	return []machineRow{
		{"humans only", service, token, []job.Gate{humans}, keep, errcode.JobNoRequirement, "only a person"},
		{
			"personal token, humans only", identity.KindPerson, token,
			[]job.Gate{humans},
			keep,
			errcode.JobNoRequirement, "only a person",
		},
		{"a named service principal", service, token, named, keep, "", ""},
		{"a named person with a token", identity.KindPerson, token, named, keep, "", ""},
		{
			"one gate with a window and one without", service, token,
			[]job.Gate{machineGate("a", window, "prn-1"), machineGate("b", none, "prn-1")},
			keep, "", "",
		},
		{
			"another machine is named", service, token,
			[]job.Gate{machineGate("default", none, "prn-9")},
			keep,
			errcode.JobNoRequirement, notNamed,
		},
		{
			"a gate for anyone",
			service,
			token,
			[]job.Gate{machineGate("default", none)},
			keep,
			errcode.JobNoRequirement,
			notNamed,
		},
		{"named in users", identity.KindPerson, token, []job.Gate{users}, keep, errcode.JobNoRequirement, notNamed},
		{"a group is named", service, token, []job.Gate{groups}, keep, errcode.JobNoRequirement, notNamed},
		{
			"the gate has a window", service, token,
			[]job.Gate{machineGate("default", window, "prn-1")},
			keep,
			errcode.MFAFreshStepRequired, "accepts no machine",
		},
		{"the starter", service, token, []job.Gate{self}, func(_ *jobsapi.Config, j *job.Job) {
			j.StartedBy = "ada"
		}, errcode.JobSelfApproval, "started the job"},
		{
			"a job token",
			identity.KindWorkload,
			identity.CredentialJobToken,
			named,
			keep,
			errcode.JobNotFound,
			refusal.ReasonPolicy,
		},
		{
			"a trust token",
			identity.KindWorkload,
			identity.CredentialTrustToken,
			named,
			keep,
			errcode.AccessDenied,
			noApprover,
		},
		{"an unknown credential", service, "other", named, keep, errcode.AccessDenied, noApprover},
		{"an unknown kind", "", token, named, keep, errcode.AccessDenied, noApprover},
		{"no reader of IDs", service, token, named, func(cfg *jobsapi.Config, _ *job.Job) {
			cfg.Principals = nil
		}, errcode.JobNoRequirement, notNamed},
		{"a failed read of the ID", service, token, named, func(cfg *jobsapi.Config, _ *job.Job) {
			cfg.Principals = brokenIDs{}
		}, errcode.AccessDenied, refusal.ReasonFailed},
	}
}

// TestApproveChecksTheMachineAtTheHandler proves that the handler alone refuses
// a machine that no gate accepts: the service of the test accepts everything.
func TestApproveChecksTheMachineAtTheHandler(t *testing.T) {
	t.Parallel()

	off := freshstep.PolicyFunc(func(context.Context) bool { return false })

	for _, tc := range machineRows() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := proofRig(t, off, tc.kind, func(cfg *jobsapi.Config) {
				j := machineJob(t, job.OperationApply, tc.gates...)
				cfg.Authenticator = credentialAuthenticator{kind: tc.kind, credential: tc.credential}
				tc.edit(cfg, &j)
				cfg.Jobs = newFakeJobs(j)
			})

			rec := r.send(t, testJob, goodApprove)
			if tc.code == "" {
				if rec.Code != http.StatusCreated || len(r.svc.called()) != 1 {
					t.Fatalf(
						"answer %d %s with %d service calls, want 201 and one",
						rec.Code,
						rec.Body,
						len(r.svc.called()),
					)
				}

				return
			}

			checkMachineRefusal(t, r, rec, tc.code, tc.reason)
		})
	}
}

// checkMachineRefusal checks the answer and the one denial of a refusal that
// never reached the service.
func checkMachineRefusal(t *testing.T, r *approveRig, rec *httptest.ResponseRecorder, code, reason string) {
	t.Helper()

	want := http.StatusForbidden
	if code == errcode.JobNotFound {
		// A job token cannot read the namespace. The route hides the job
		// before it asks whether the caller can approve it.
		want = http.StatusNotFound
	}

	if strings.Contains(rec.Body.String(), "hunter2") || strings.Contains(rec.Body.String(), "/var/lib") {
		t.Fatal("the answer includes details of the driver error")
	}

	if rec.Code != want || len(r.svc.called()) != 0 {
		t.Fatalf("answer %d %s with %d service calls, want %d and none", rec.Code, rec.Body, len(r.svc.called()), want)
	}

	errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, rec.Code, rec.Body.Bytes(),
		errcodetest.Want{Code: code, Args: nil, RequestBody: nil})

	if n := len(r.entries.entries); n != 1 || r.entries.entries[0].Outcome != audit.OutcomeDenied ||
		!strings.Contains(r.entries.entries[0].Reason, reason) {
		t.Fatalf("entries = %+v, want one denial with %q", r.entries.entries, reason)
	}
}

// TestRejectNeedsNoNamedMachine shows that a machine with job:approve
// and job:cancel can reject a job even when no gate names it.
func TestRejectNeedsNoNamedMachine(t *testing.T) {
	t.Parallel()

	r := proofRig(t, nil, identity.KindService, func(cfg *jobsapi.Config) {
		cfg.Jobs = newFakeJobs(machineJob(t, job.OperationApply, machineGate("default", gate.NoFreshAuth())))
	})

	r.authz.holds[string(identity.ActionJobCancel)+" opentofu:acme/net"] = true

	rec := r.send(t, testJob, `{"verdict":"reject"}`)
	if rec.Code != http.StatusCreated || len(r.svc.called()) != 1 {
		t.Fatalf("answer %d %s with %d service calls, want 201 and one", rec.Code, rec.Body, len(r.svc.called()))
	}
}

// TestDestroyWithNoStepRefusesOthers sends the approval of a destroy to that
// check of the handler alone, as if the check of the machine were missing.
func TestDestroyWithNoStepRefusesOthers(t *testing.T) {
	t.Parallel()

	var p identity.Principal

	p.Subject, p.Kind, p.Credential = "bo", identity.KindPerson, identity.CredentialSession
	if err := jobsapi.CheckDestroyNoStep(p); err != nil {
		t.Errorf("a person in a session = %v, want no refusal", err)
	}

	for _, c := range []identity.Credential{identity.CredentialJobToken, identity.CredentialTrustToken, "other"} {
		p.Credential = c
		if err := jobsapi.CheckDestroyNoStep(p); !errors.Is(err, job.ErrAuthStale) {
			t.Errorf("the credential %q = %v, want ErrAuthStale", c, err)
		}
	}
}
