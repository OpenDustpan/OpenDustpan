package job_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

var errGitHostDown = errors.New("the Git host does not answer")

const baseCommit = "1111111111111111111111111111111111111111"

// newEditRig returns a service whose planner plans a write-back.
func newEditRig(t *testing.T) *rig {
	t.Helper()

	return newRig(t, func(c *job.ServiceConfig, r *rig) {
		c.Executors = append(c.Executors, svcExecutor{kind: job.ExecutorWriteBack, err: nil})
		r.authz.allow[string(job.ActionUnitWriteBack)+" "+r.unit.String()] = true

		plan := r.planner.spec
		r.planner.spec = func(u identity.Object, req *job.StartRequest) job.Spec {
			spec := plan(u, req)
			spec.Executor, spec.Steps, spec.Pool = job.ExecutorWriteBack, nil, ""
			spec.Edits, spec.Delivery = req.Edits, job.DeliveryReviewRequest
			spec.Location.Revision = baseCommit

			return spec
		}
	})
}

func (r *rig) edit(key, value string) job.StartRequest {
	req := r.plan(key)
	req.Operation, req.Executor = job.OperationApply, job.ExecutorWriteBack
	req.Edits = []job.FileEdit{{Path: "web.auto.tfvars.json", Keys: map[string][]byte{"size": []byte(value)}}}

	return req
}

// TestStartRetryOfEditsAsksNoPlanner proves that a retry of a start with edits
// gives the first job while the Git host is down.
func TestStartRetryOfEditsAsksNoPlanner(t *testing.T) {
	t.Parallel()

	r := newEditRig(t)

	first, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.edit("key-1", "3"))
	if err != nil || !created {
		t.Fatalf("StartOnce = created %v, %v; want a new job", created, err)
	}

	r.planner.err = errGitHostDown

	again, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.edit("key-1", "3"))
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("retry = %s, created %v, %v; want the job %s", again.ID, created, err, first.ID)
	}

	if _, _, err = r.svc.StartOnce(t.Context(), actorOf("ada"), r.edit("key-1", "4")); !errors.Is(err,
		job.ErrKeyConflict) {
		t.Fatalf("the key with another value = %v, want ErrKeyConflict", err)
	}

	if _, _, err = r.svc.StartOnce(t.Context(), actorOf("ada"), r.edit("key-2", "3")); !errors.Is(err,
		errGitHostDown) {
		t.Fatalf("a new key = %v, want the error of the planner", err)
	}

	if len(r.store.creates) != 1 {
		t.Fatalf("the retries created %d jobs", len(r.store.creates)-1)
	}
}

// TestStartRetryOfEditsIsAuthorized proves that a caller who lost the action
// gets no answer with the first job, and that a store that fails gives no job.
func TestStartRetryOfEditsIsAuthorized(t *testing.T) {
	t.Parallel()

	r := newEditRig(t)
	// The request names no executor, so the action of an apply on a runner
	// passes the first check. The actions of the job decide.
	r.authz.allow[string(job.ActionUnitRunApply)+" "+r.unit.String()] = true

	req := r.edit("key-1", "3")
	req.Executor = ""

	if _, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req); err != nil {
		t.Fatal(err)
	}

	r.store.keyErr = errGitHostDown

	if _, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req); !errors.Is(err, errGitHostDown) {
		t.Fatalf("a store that fails = %v, want its error", err)
	}

	r.store.keyErr = nil
	delete(r.authz.allow, string(job.ActionUnitWriteBack)+" "+r.unit.String())

	if j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req); !errors.Is(err, identity.ErrDenied) ||
		j.ID != "" {
		t.Fatalf("a caller without the action got the job %q, %v; want ErrDenied", j.ID, err)
	}
}
