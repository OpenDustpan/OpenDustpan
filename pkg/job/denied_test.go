package job_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestStartDenialNamesTheRefusedAction proves that a refusal of the
// authorizer is a *job.DeniedError that names the action and the object that
// the authorizer refused, and still wraps identity.ErrDenied.
func TestStartDenialNamesTheRefusedAction(t *testing.T) {
	t.Parallel()

	repo := job.Location{Connection: "", Repository: "acme/infra", Ref: "main", Directory: "", Revision: ""}
	acme := identity.NamespaceObject("acme")

	breakGlass := func(req *job.StartRequest) {
		req.BreakGlass = &job.BreakGlass{Reason: "incident", Freeze: ""}
	}

	tests := []struct {
		name      string
		revoke    identity.Action
		change    func(req *job.StartRequest)
		freezes   []job.Freeze
		wantNSObj bool
		frozen    bool
	}{
		{"the start action", job.ActionUnitRunPlan, func(*job.StartRequest) {}, nil, false, false},
		{
			"the action of a pool", job.ActionNamespaceManageRunners,
			func(req *job.StartRequest) { req.Pool = "ci" }, nil, true, false,
		},
		{
			"the action of a location", job.ActionUnitDefineSteps,
			func(req *job.StartRequest) { req.Location = repo }, nil, false, false,
		},
		{
			"the action of a connection", job.ActionNamespaceUseGitHostConnection,
			func(req *job.StartRequest) {
				req.Location = repo
				req.Location.Connection = "gitconn-1"
			}, nil, true, false,
		},
		{
			"the action of a break-glass in a freeze", job.ActionNamespaceBreakFreeze,
			breakGlass,
			[]job.Freeze{activeFreeze()},
			true, true,
		},
		{
			"the action of a break-glass with no active freeze", job.ActionNamespaceBreakFreeze,
			breakGlass,
			[]job.Freeze{futureFreeze()},
			true, false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := freezeRig(t, svcFreezes{list: tt.freezes, err: nil})

			want := r.unit
			if tt.wantNSObj {
				want = acme
			}

			delete(r.authz.allow, string(tt.revoke)+" "+want.String())

			req := r.plan("")
			tt.change(&req)

			_, err := r.svc.Start(t.Context(), actorOf("ada"), req)

			if tt.frozen {
				checkFrozenRefusal(t, err, tt.revoke, want)
				return
			}

			checkDenied(t, err, tt.revoke, want)
		})
	}
}

// checkFrozenRefusal fails the test unless err is a *job.StartRefusalError
// that wraps job.ErrFrozen and names action on object.
func checkFrozenRefusal(t *testing.T, err error, action identity.Action, object identity.Object) {
	t.Helper()

	var refused *job.StartRefusalError
	if !errors.As(err, &refused) || !errors.Is(err, job.ErrFrozen) {
		t.Fatalf("Start = %v, want a *job.StartRefusalError that wraps job.ErrFrozen", err)
	}

	if refused.Action != action || refused.Object.String() != object.String() {
		t.Fatalf("refusal = %s on %s, want %s on %s", refused.Action, refused.Object.String(), action,
			object.String())
	}
}

// checkDenied fails the test unless err is a *job.DeniedError that wraps
// identity.ErrDenied and names action on object.
func checkDenied(t *testing.T, err error, action identity.Action, object identity.Object) {
	t.Helper()

	var denied *job.DeniedError
	if !errors.As(err, &denied) || !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("Start = %v, want a *job.DeniedError that wraps identity.ErrDenied", err)
	}

	if denied.Action != action || denied.Object.String() != object.String() {
		t.Fatalf("denial = %s on %s, want %s on %s", denied.Action, denied.Object.String(), action,
			object.String())
	}
}

// TestDeniedErrorWithNoCause proves that a DeniedError with no Err still
// wraps identity.ErrDenied and names its action and object.
func TestDeniedErrorWithNoCause(t *testing.T) {
	t.Parallel()

	err := &job.DeniedError{Action: job.ActionUnitRunApply, Object: identity.NamespaceObject("acme"), Err: nil}

	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("errors.Is(%v, identity.ErrDenied) = false, want true", err)
	}

	if got, want := err.Error(), identity.ErrDenied.Error()+": unit:run-apply on acme"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

// TestStartRefusalNamesTheStartAction proves that a refusal after the plan of
// the job (the store, for a freeze or a limit, and the policy) is a
// *job.StartRefusalError that names the start action of the planned job on
// its unit, keeps the cause for errors.Is, and keeps the text of the cause.
func TestStartRefusalNamesTheStartAction(t *testing.T) {
	t.Parallel()

	denyPolicy := func(_ *job.ServiceConfig, r *rig) {
		r.decider.decision = job.Decision{Allow: false, Reason: "no changes today", Gates: nil, PolicyVersion: "v1"}
	}

	tests := []struct {
		name   string
		op     job.Operation
		option rigOption
		cause  error
		want   identity.Action
	}{
		{
			"a freeze of a destroy", job.OperationDestroy, storeFails(job.ErrFrozen), job.ErrFrozen,
			job.ActionUnitRunDestroy,
		},
		{"a limit of an apply", job.OperationApply, storeFails(job.ErrLimit), job.ErrLimit, job.ActionUnitRunApply},
		{"the policy of a plan", job.OperationPlan, denyPolicy, job.ErrPolicyDenied, job.ActionUnitRunPlan},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, tt.option)
			r.authz.allow[string(job.ActionUnitRunApply)+" "+r.unit.String()] = true
			r.authz.allow[string(job.ActionUnitRunDestroy)+" "+r.unit.String()] = true

			req := r.plan("")
			req.Operation = tt.op

			_, err := r.svc.Start(t.Context(), actorOf("ada"), req)

			refused, ok := errors.AsType[*job.StartRefusalError](err)
			if !ok || !errors.Is(err, tt.cause) {
				t.Fatalf("Start = %v, want a *job.StartRefusalError that wraps %v", err, tt.cause)
			}

			if refused.Action != tt.want || refused.Object.String() != r.unit.String() {
				t.Fatalf("refusal = %s on %s, want %s on %s", refused.Action, refused.Object.String(), tt.want,
					r.unit.String())
			}

			if refused.Err == nil || err.Error() != refused.Err.Error() {
				t.Fatalf("Error() = %q, want the text of the cause", err.Error())
			}
		})
	}
}

// TestStartRefusalErrorWithNoCause proves that a StartRefusalError with no
// Err gives a fixed text and wraps nothing.
func TestStartRefusalErrorWithNoCause(t *testing.T) {
	t.Parallel()

	err := &job.StartRefusalError{Action: job.ActionUnitRunApply, Object: identity.NamespaceObject("acme"), Err: nil}

	if got := err.Error(); got != "the start of the job is refused" {
		t.Fatalf("Error() = %q, want a fixed text", got)
	}

	if err.Unwrap() != nil {
		t.Fatalf("Unwrap() = %v, want nil", err.Unwrap())
	}
}
