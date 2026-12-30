package job_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errGitHostDown = errors.New("the Git host does not answer")

const baseCommit = "1111111111111111111111111111111111111111"

// newEditRig returns a service whose planner plans a write-back.
func newEditRig(t *testing.T) *rig {
	t.Helper()

	return newRig(t, planEdits)
}

// planEdits makes the planner of a rig plan a write-back.
func planEdits(c *job.ServiceConfig, r *rig) {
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
}

// TestStartOfEditsKeepsTheCommitOfThePlanner proves that a start with edits asks
// the Git host for no commit, gets no source snapshot and does not count toward the
// limit of the starts that make no job. The commit is the one of the server.
func TestStartOfEditsKeepsTheCommitOfThePlanner(t *testing.T) {
	t.Parallel()

	r, p := codeRig(t, branchHead(), nil, planEdits, func(c *job.ServiceConfig, _ *rig) {
		c.RefProtected = protectMain{}
		c.SourceLimit = func(string, namespace.Name, time.Time) (func(), error) {
			return nil, &job.SourceLimitError{After: time.Minute}
		}
	})

	req := r.edit("", "3")
	req.Location = job.Location{
		Connection: "gh-1", Repository: "acme/infra", Ref: "main", Directory: "", Revision: "",
	}

	j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
	if err != nil {
		t.Fatalf("StartOnce = %v", err)
	}

	if j.Spec.Location.Revision != baseCommit || j.Spec.RevisionSource() != job.RevisionServer ||
		j.Spec.RefProtected || len(p.asked) != 0 || len(p.fetched) != 0 {
		t.Errorf(
			"commit %q from %q, protected %v, %d calls to the Git host, %d snapshots; want the commit of the planner",
			j.Spec.Location.Revision,
			j.Spec.RevisionSource(),
			j.Spec.RefProtected,
			len(p.asked),
			len(p.fetched),
		)
	}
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

// TestStartRetryOfEditsKeepsTheSource proves that the lookup of a retry uses the
// source of the request, as the stored job does, and not a fixed one.
func TestStartRetryOfEditsKeepsTheSource(t *testing.T) {
	t.Parallel()

	r := newEditRig(t)
	req := r.edit("key-1", "3")
	req.Source = job.SourceForge

	first, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
	if err != nil || !created {
		t.Fatalf("StartOnce = created %v, %v; want a new job", created, err)
	}

	r.planner.err = errGitHostDown

	again, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("retry = %s, created %v, %v; want the job %s", again.ID, created, err, first.ID)
	}

	if _, _, err = r.svc.StartOnce(t.Context(), actorOf("ada"), r.edit("key-1", "3")); !errors.Is(err,
		job.ErrKeyConflict) {
		t.Fatalf("the key with another source = %v, want ErrKeyConflict", err)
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

// TestStartRetryOfEditsComparesTheStarter proves that a new principal with the subject of
// the starter does not get the job of the old principal.
func TestStartRetryOfEditsComparesTheStarter(t *testing.T) {
	t.Parallel()

	for _, source := range []job.SourceKind{job.SourceAPI, job.SourceForge} {
		t.Run(string(source), func(t *testing.T) {
			t.Parallel()

			var ids fakePrincipalIDs

			ids.id = "prn-old"
			r := newRig(t, planEdits, func(c *job.ServiceConfig, _ *rig) { c.Principals = &ids })

			req := r.edit("key-1", "3")
			req.Source = source

			first, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
			if err != nil {
				t.Fatal(err)
			}

			again, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
			if err != nil || again.ID != first.ID {
				t.Fatalf("the retry of the starter = %q, %v; want the job %q", again.ID, err, first.ID)
			}

			ids.id = "prn-new"

			j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
			if !errors.Is(err, job.ErrKeyConflict) || j.ID != "" {
				t.Errorf("a new principal with the subject got the job %q, %v; want ErrKeyConflict", j.ID, err)
			}
		})
	}
}

// freshKey marks a context of a check that reads the current roles.
type freshKey struct{}

// staleAuthz allows each action, as an old cache of the request can do, until a check
// asks for the current roles.
type staleAuthz struct{ current identity.Authorizer }

func (a staleAuthz) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if ctx.Value(freshKey{}) == nil {
		return nil
	}

	return a.current.Authorize(ctx, p, action, obj)
}

func (a staleAuthz) ListObjects(
	ctx context.Context, p identity.Principal, action identity.Action,
) (identity.Scope, error) {
	return a.current.ListObjects(ctx, p, action)
}

// TestStartRetryOfEditsReadsTheRoleAgain proves that a retry of a start with edits gives no
// job to a caller who lost the write-back action, also when the request keeps the old role.
//
// Guard under test: freshAccess in replay.
func TestStartRetryOfEditsReadsTheRoleAgain(t *testing.T) {
	t.Parallel()

	r := newRig(t, planEdits, func(c *job.ServiceConfig, _ *rig) {
		c.Authorizer = staleAuthz{current: c.Authorizer}
		c.FreshAccess = func(ctx context.Context) context.Context { return context.WithValue(ctx, freshKey{}, true) }
	})

	first, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.edit("key-1", "3"))
	if err != nil {
		t.Fatal(err)
	}

	again, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.edit("key-1", "3"))
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("the retry = %q, created %v, %v; want the job %q", again.ID, created, err, first.ID)
	}

	delete(r.authz.allow, string(job.ActionUnitWriteBack)+" "+r.unit.String())

	j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.edit("key-1", "3"))
	if !errors.Is(err, identity.ErrDenied) || j.ID != "" {
		t.Errorf("the retry with no write-back action = %q, %v; want ErrDenied and no job", j.ID, err)
	}
}

// TestStartEntryOfALongPath starts an edit of a file with the longest path that
// the settings of a unit allow. The audit entry is valid and has the path and the
// key, and not the value.
func TestStartEntryOfALongPath(t *testing.T) {
	t.Parallel()

	const suffix = ".auto.tfvars.json"

	r := newEditRig(t)
	req := r.edit("", `"canary"`)
	req.Edits[0].Path = strings.Repeat("a", 255-len(suffix)) + suffix

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), req); err != nil {
		t.Fatalf("Start = %v", err)
	}

	for _, e := range r.store.creates[0].entries {
		if err := e.Validate(); err != nil {
			t.Errorf("the entry is not valid: %v", err)
		}

		text := fmt.Sprint(e.Changes)
		if !strings.Contains(text, req.Edits[0].Path) || !strings.Contains(text, "size") ||
			strings.Contains(text, "canary") {
			t.Errorf("changes = %s", text)
		}
	}
}
