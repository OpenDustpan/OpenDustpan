package job_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// driverText is the start of the text of errDriver.
const driverText = "driver:"

// planKey is the entry of svcAuthorizer for the plan action on the unit of r.
func planKey(r *rig) string { return string(job.ActionUnitRunPlan) + " " + r.unit.String() }

// TestStartChecksTheGrantAfterTheGitHost proves that no kind of start stores a job for a
// caller who lost the grant while the Git host answered.
//
// Guard under test: checkStartWrite.
func TestStartChecksTheGrantAfterTheGitHost(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(a *job.Actor, req *job.StartRequest){
		"a direct start": func(*job.Actor, *job.StartRequest) {},
		"a manual fire": func(_ *job.Actor, req *job.StartRequest) {
			req.Trigger = &job.TriggerRef{ID: "trg-1", Saver: "user:grace"}
		},
		"a drift check": func(_ *job.Actor, req *job.StartRequest) {
			req.Purpose, req.Operation = job.PurposeDriftCheck, job.OperationRefresh
		},
		"an agent": func(a *job.Actor, _ *job.StartRequest) { a.Agent = agentRefOf("dusty") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r, p := codeRig(t, branchHead(), nil)
			p.resolve = func(context.Context) (commit, error) {
				delete(r.authz.allow, planKey(r))

				return branchHead(), nil
			}

			a, req := actorOf("ada"), codeRequest(r, "main", "")
			change(&a, &req)

			_, created, err := r.svc.StartOnce(t.Context(), a, req)
			if !errors.Is(err, identity.ErrDenied) || created || len(p.asked) != 1 || len(r.store.creates) != 0 {
				t.Errorf(
					"start = created %v, %v, with %d calls to the Git host and %d writes; want ErrDenied and no write",
					created,
					err,
					len(p.asked),
					len(r.store.creates),
				)
			}
		})
	}
}

// TestStartReadsTheRoleAgainAfterTheGitHost proves that the check after the Git host reads
// the roles of the caller again, also when the request keeps the roles that it read.
//
// Guard under test: the uncached context of startRequest.
func TestStartReadsTheRoleAgainAfterTheGitHost(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(req *job.StartRequest){
		"a direct start": func(*job.StartRequest) {},
		"a manual fire": func(req *job.StartRequest) {
			req.Trigger = &job.TriggerRef{ID: "trg-1", Saver: "user:grace"}
		},
		"a drift check": func(req *job.StartRequest) {
			req.Purpose, req.Operation = job.PurposeDriftCheck, job.OperationRefresh
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newHousekeepingWorld(t, nil, "acme")
			x, p := newCodeFollows(t, func(c *job.ServiceConfig, _ *rig) { c.Authorizer = w.authz })
			ctx, removePlan := warmFollowsRole(t, w, x)
			p.resolve = func(context.Context) (commit, error) {
				removePlan()

				return branchHead(), nil
			}

			a, req := actorOf(x.service.Subject), x.plan("")
			a.Principal.Kind, a.Principal.Credential = identity.KindService, identity.CredentialServer
			change(&req)

			_, created, err := x.svc.StartOnce(ctx, a, req)
			if !errors.Is(err, identity.ErrDenied) || created || len(p.asked) != 1 || len(x.store.creates) != 0 {
				t.Errorf(
					"start = created %v, %v, with %d calls to the Git host and %d writes; want ErrDenied and no write",
					created,
					err,
					len(p.asked),
					len(x.store.creates),
				)
			}
		})
	}
}

// TestStartChecksTheRequestAfterTheGitHost proves that the late check covers the actions
// that the location of the request needs, and not only the start action.
//
// Guard under test: RequestRequirements in checkStartWrite.
func TestStartChecksTheRequestAfterTheGitHost(t *testing.T) {
	t.Parallel()

	r, p := codeRig(t, branchHead(), nil)
	p.resolve = func(context.Context) (commit, error) {
		delete(r.authz.allow, string(job.ActionNamespaceUseGitHostConnection)+" "+
			identity.NamespaceObject(r.unit.Namespace()).String())

		return branchHead(), nil
	}

	_, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", ""))
	if !errors.Is(err, identity.ErrDenied) || created || len(p.asked) != 1 || len(r.store.creates) != 0 {
		t.Errorf("start = created %v, %v, with %d calls to the Git host and %d writes; want ErrDenied and no write",
			created, err, len(p.asked), len(r.store.creates))
	}
}

// TestStartRetryChecksTheJobOfTheKey proves that a retry gets the job of its key only
// when the caller holds the actions of that job and is the principal that started it.
func TestStartRetryChecksTheJobOfTheKey(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		change func(j *job.Job)
		want   error
	}{
		// The settings of the unit gave the first job another executor.
		"an action that the caller does not hold": {
			func(j *job.Job) { j.Spec.Operation = job.OperationApply }, identity.ErrDenied,
		},
		"another principal with the subject": {func(j *job.Job) { j.StartedByID = "prn-old" }, job.ErrKeyConflict},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r, p := codeRig(t, branchHead(), nil)

			req := codeRequest(r, "main", "")
			req.IdempotencyKey = "key"

			if _, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req); err != nil {
				t.Fatalf("StartOnce = %v", err)
			}

			for key, j := range p.keys {
				tt.change(&j)
				p.keys[key] = j
			}

			j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
			if !errors.Is(err, tt.want) || j.ID != "" {
				t.Errorf("the retry = the job %q, %v; want %v and no job", j.ID, err, tt.want)
			}
		})
	}
}

// TestFollowsRetryChecksAgain proves that a retry of an automatic start gives no job when
// the trigger or the grant goes away after the first check.
func TestFollowsRetryChecksAgain(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(x *followsFixture){
		"the trigger is off":   func(x *followsFixture) { x.row.Enabled = false },
		"the grant is revoked": func(x *followsFixture) { delete(x.authz.allow, planKey(x.rig)) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			x, p := newCodeFollows(t)
			if _, _, err := job.StartFollows(t.Context(), x.svc, x.admission); err != nil {
				t.Fatalf("start = %v", err)
			}

			p.onKey = func() { change(x) }

			j, _, err := job.StartFollows(t.Context(), x.svc, x.admission)
			if !errors.Is(err, identity.ErrDenied) || j.ID != "" {
				t.Errorf("the retry = the job %q, %v; want ErrDenied and no job", j.ID, err)
			}
		})
	}
}

// TestFollowsHidesTheTextOfAFailure proves that an automatic start gets a fixed error for
// a failure that can hold text of the database, that only the log has the text, and that a refusal of the server keeps
// its type.
//
// Guard under test: followsError.
func TestFollowsHidesTheTextOfAFailure(t *testing.T) {
	t.Parallel()

	wait := &job.SourceUnavailableError{After: 7 * time.Second}

	for name, tt := range map[string]struct {
		host, filter, want error
		logged             bool
	}{
		"a database error at the connection": {errDriver, nil, job.ErrFollowsUnavailable, true},
		"an error of the source filter":      {nil, errDriver, job.ErrFollowsUnavailable, true},
		"a refused connection":               {identity.ErrDenied, nil, identity.ErrDenied, false},
		"a missing ref":                      {job.ErrRefNotFound, nil, job.ErrRefNotFound, false},
		"an outage with a wait":              {wait, nil, job.ErrSourceUnavailable, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var log bytes.Buffer

			x, p := newCodeFollows(t, func(c *job.ServiceConfig, _ *rig) {
				c.Log = slog.New(slog.NewTextHandler(&log, nil))
			})
			p.filterErr = tt.filter
			p.resolve = func(context.Context) (commit, error) { return branchHead(), tt.host }

			_, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
			if !errors.Is(err, tt.want) || created || strings.Contains(err.Error(), driverText) {
				t.Errorf("start = created %v, %v; want %v with no text of the database", created, err, tt.want)
			}

			if got := strings.Contains(log.String(), driverText); got != tt.logged {
				t.Errorf("the log has the text: %v, want %v", got, tt.logged)
			}

			if u, ok := errors.AsType[*job.SourceUnavailableError](err); errors.Is(tt.want, job.ErrSourceUnavailable) &&
				(!ok || u.After != wait.After) {
				t.Errorf("start = %v, want the wait of the Git host", err)
			}
		})
	}
}

// TestFollowsKeepsTheLimitAndTheUnsupportedJob proves that an automatic start can tell a
// limit with its wait and a job that the server can never run from an outage.
func TestFollowsKeepsTheLimitAndTheUnsupportedJob(t *testing.T) {
	t.Parallel()

	x, _ := newCodeFollows(t, func(c *job.ServiceConfig, _ *rig) {
		c.SourceLimit = func(string, namespace.Name, time.Time) (func(), error) {
			return nil, &job.SourceLimitError{After: 9 * time.Second}
		}
	})

	_, _, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if limit, ok := errors.AsType[*job.SourceLimitError](err); !ok || limit.After != 9*time.Second {
		t.Errorf("a start over the limit = %v, want the limit with its wait", err)
	}

	x, _ = newCodeFollows(t, func(c *job.ServiceConfig, _ *rig) { c.SourceFilter = nil })

	_, _, err = job.StartFollows(t.Context(), x.svc, x.admission)
	if !errors.Is(err, job.ErrUnsupported) || errors.Is(err, job.ErrFollowsUnavailable) {
		t.Errorf("a start on a server that fetches no code = %v, want ErrUnsupported", err)
	}
}
