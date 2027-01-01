package job_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

func TestDestroyProofAtFinalAuthorization(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		age    time.Duration
		window gate.FreshAuth
		want   error
	}{
		{"MFA expires", job.ConfirmFreshness, gate.NoFreshAuth(), job.ErrAuthStale},
		{"gate expires", time.Minute, windowOf(60), job.ErrStepWindow},
		{"inclusive edge", time.Minute - time.Millisecond, windowOf(60), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, delayFinalApproval)
			r.seed(func(j *job.Job) {
				j.Spec.Operation = job.OperationDestroy
				j.Phases[1].Gates[0].FreshAuth = tc.window
			})
			a := actorOf("carol")
			a.Principal.Kind, a.Principal.Credential = identity.KindPerson, identity.CredentialSession
			a.ConfirmAuth, a.AuthAt = job.ConfirmAuthMFA, r.now.Add(-tc.age)
			_, err := r.svc.Approve(t.Context(), a, approveID, job.VerdictApprove, r.binding(), "")
			if !errors.Is(err, tc.want) {
				t.Fatalf("Approve = %v, want %v", err, tc.want)
			}
			if tc.want != nil && (!errors.Is(err, job.ErrAuthStale) || len(r.store.applies) != 0) {
				t.Fatalf("Approve = %v, writes = %d, want stale and no write", err, len(r.store.applies))
			}
		})
	}
}

func delayFinalApproval(cfg *job.ServiceConfig, r *rig) {
	cfg.Approvers = openPolicy()
	for _, action := range []identity.Action{job.ActionJobRead, job.ActionJobApprove} {
		r.authz.allow[string(action)+" "+r.unit.String()] = true
	}
	// The second approval decision finishes one millisecond later.
	cfg.Now = func() time.Time {
		if len(r.authz.asked) >= 4 {
			return r.now.Add(time.Millisecond)
		}
		return r.now
	}
}
