package jobs_test

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/api/apidesc/apidesctest"
	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// kindAuthenticator accepts the test token and answers a principal of one kind.
type kindAuthenticator struct {
	kind identity.Kind
}

func (a kindAuthenticator) AuthenticateToken(ctx context.Context, token string) (identity.Principal, error) {
	p, err := tokenAuthenticator{}.AuthenticateToken(ctx, token)
	if err != nil {
		return identity.Principal{}, err
	}

	p.Kind = a.kind
	p.Credential = identity.CredentialAccessToken

	return p, nil
}

func proofRig(t *testing.T, policy freshstep.Policy, kind identity.Kind, configure func(*jobsapi.Config)) *approveRig {
	t.Helper()
	r := newApproveRig(t, holdsApprove()...)
	j := runningJob(t, testJob)
	j.Spec.Operation = job.OperationDestroy
	j.StartedByID = "prn-1"
	j.State = job.StateAwaitingApproval

	namespaces, err := namespace.NewService(
		namespace.Config{Store: fakeNamespaces{}, Now: nil, Installation: "test-region"},
	)
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	cfg := jobsapi.Config{
		Idempotency:       nil,
		AddressGate:       nil,
		Edits:             nil,
		Decisions:         nil,
		Principals:        requesterIDs{},
		Namespaces:        namespaces,
		Jobs:              newFakeJobs(j),
		Units:             nil,
		Artifacts:         nil,
		PlanReaders:       nil,
		PlanRevealers:     nil,
		Starter:           r.svc,
		Workers:           nil,
		Pools:             nil,
		Runners:           nil,
		Authenticator:     kindAuthenticator{kind: kind},
		Authorizer:        r.authz,
		Audit:             r.entries,
		OnAuditFailure:    nil,
		DenialLimiter:     nil,
		Sessions:          nil,
		Logger:            slog.New(slog.DiscardHandler),
		Logs:              nil,
		Cursors:           nil,
		Freezes:           nil,
		Now:               nil,
		Approvers:         gate.ApproverPolicy{Production: false, IsDev: nil},
		FreshPolicy:       policy,
		Unstored:          nil,
		UnstoredInstaller: nil,
		LastDurable:       nil,
		StateGuard:        nil,
	}
	if configure != nil {
		configure(&cfg)
	}
	handler, err := jobsapi.NewHandler(cfg)
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	r.h = testHandler{Handler: handler, served: apidesctest.CheckStatus(t, handler)}
	r.svc.job = j

	return r
}

// machineJob returns a job of op that bo started and that waits for approval,
// with the gates gates. The ID of the caller of the tests is prn-1.
func machineJob(t *testing.T, op job.Operation, gates ...job.Gate) job.Job {
	t.Helper()

	j := runningJob(t, testJob)
	j.Spec.Operation = op
	j.StartedBy, j.StartedByID = "bo", "prn-2"
	j.State = job.StateAwaitingApproval
	j.Phases[j.Current].Gates = gates

	return j
}

// machineGate returns an approval gate that names the machines ids.
func machineGate(name string, fresh gate.FreshAuth, ids ...string) job.Gate {
	var g job.Gate
	g.Type, g.Name, g.Approvals, g.MachineIDs, g.FreshAuth = job.GateApproval, name, 1, ids, fresh

	return g
}

// TestDestroyApprovalByTokenFollowsSetting proves that a named machine
// approves a destroy with the setting off, and that the handler refuses it with
// the setting on, with no help from the service. It also proves that a nil
// policy refuses, and that a workload or an agent never gets the skip.
func TestDestroyApprovalByTokenFollowsSetting(t *testing.T) {
	t.Parallel()

	off := freshstep.PolicyFunc(func(context.Context) bool { return false })
	on := freshstep.PolicyFunc(func(context.Context) bool { return true })
	const forbidden, fresh, denied = http.StatusForbidden, errcode.MFAFreshStepRequired, errcode.AccessDenied

	tests := []struct {
		name      string
		policy    freshstep.Policy
		kind      identity.Kind
		status    int
		code      string
		wantCalls int
	}{
		{"setting off", off, identity.KindPerson, http.StatusCreated, "", 1},
		{"setting on", on, identity.KindPerson, forbidden, fresh, 0},
		{"no policy", nil, identity.KindPerson, forbidden, fresh, 0},
		{"setting off, service principal", off, identity.KindService, http.StatusCreated, "", 1},
		{"setting off, workload principal", off, identity.KindWorkload, forbidden, denied, 0},
		{"setting off, agent principal", off, identity.KindAgent, forbidden, denied, 0},
		{"setting on, agent principal", on, identity.KindAgent, forbidden, denied, 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := proofRig(t, tc.policy, tc.kind, func(cfg *jobsapi.Config) {
				cfg.Jobs = newFakeJobs(machineJob(t, job.OperationDestroy,
					machineGate("default", gate.NoFreshAuth(), "prn-1")))
			})

			rec := r.send(t, testJob, goodApprove)
			if rec.Code != tc.status || len(r.svc.called()) != tc.wantCalls {
				t.Fatalf("status = %d, service calls = %d; want %d and %d",
					rec.Code, len(r.svc.called()), tc.status, tc.wantCalls)
			}

			if tc.code == "" {
				return
			}

			errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, rec.Code, rec.Body.Bytes(),
				errcodetest.Want{Code: tc.code, Args: nil, RequestBody: nil})
		})
	}
}
