package job_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// unavailable starts the plan while a dependency fails. The caller must see
// that this is not a denial, and must not see the text of the cause.
func (x *followsFixture) unavailable(t *testing.T, planned, attempts int) {
	t.Helper()

	j, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
	checkFollowsOutage(t, err)
	if created || !reflect.ValueOf(j).IsZero() {
		t.Fatal("a failed check returned a job")
	}

	x.checkRefusalEffects(t, planned, attempts)
}

func checkFollowsOutage(t *testing.T, err error) {
	t.Helper()

	if !errors.Is(err, job.ErrCheckUnavailable) || !errors.Is(err, job.ErrFollowsUnavailable) ||
		err.Error() != "the server cannot check the automatic start now" {
		t.Fatalf("want the fixed error of a failed automatic check, got %v", err)
	}
	for _, cause := range []error{identity.ErrDenied, job.ErrInvalid, errFollowsRead, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, cause) {
			t.Fatalf("the caller can match %v", cause)
		}
	}
}

func TestFollowsOutageBeforeRefusal(t *testing.T) {
	t.Parallel()

	for _, refusal := range []error{identity.ErrDenied, job.ErrInvalid} {
		t.Run(refusal.Error(), func(t *testing.T) {
			t.Parallel()

			x := newFollows(t)
			x.failure = errors.Join(refusal, job.ErrCheckUnavailable, errFollowsRead)
			x.unavailable(t, 0, 0)
			if x.reads != 1 || len(x.ids.asked) != 0 {
				t.Fatal("the start did not stop at the evidence read")
			}
		})
	}
}

func TestFollowsGrantOutageBeforeDenial(t *testing.T) {
	t.Parallel()

	x := newFollows(t)
	failure := errors.Join(identity.ErrDenied, job.ErrCheckUnavailable, errFollowsRead)
	x.authz.fail = map[string]error{string(job.ActionUnitRunPlan) + " " + x.unit.String(): failure}
	x.unavailable(t, 0, 0)
	if x.reads != 0 || len(x.ids.asked) != 0 {
		t.Fatal("read protected evidence after a failed grant check")
	}
}

func TestOrdinaryStartGrantFailure(t *testing.T) {
	t.Parallel()

	var calls atomic.Int64
	r := newRig(t, func(c *job.ServiceConfig, _ *rig) {
		c.Authorizer = nthFailure{Authorizer: c.Authorizer, calls: &calls, n: 2}
	})
	j, created, err := r.svc.StartOnce(t.Context(), actorOf("user:alice"), r.plan(""))
	if !errors.Is(err, errFollowsRead) || errors.Is(err, job.ErrCheckUnavailable) ||
		errors.Is(err, job.ErrFollowsUnavailable) || created || !reflect.ValueOf(j).IsZero() {
		t.Fatalf("ordinary start with a failed grant check = %v, created %v", err, created)
	}
	r.checkRefusalEffects(t, 0, 0)
}

func TestFollowsOutage(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*followsFixture){
		"evidence": func(x *followsFixture) { x.failure = errFollowsRead },
		"timeout":  func(x *followsFixture) { x.failure = context.DeadlineExceeded },
		"subject":  func(x *followsFixture) { x.ids.err = errFollowsRead },
		"grants": func(x *followsFixture) {
			x.authz.fail = map[string]error{string(job.ActionUnitRunPlan) + " " + x.unit.String(): errFollowsRead}
		},
	} {
		t.Run("admission "+name, func(t *testing.T) {
			t.Parallel()

			x := newFollows(t)
			change(x)
			x.unavailable(t, 0, 0)
		})
		t.Run("write "+name, func(t *testing.T) {
			t.Parallel()

			x := newFollows(t)
			plan := x.planner.spec
			x.planner.spec = func(u identity.Object, r *job.StartRequest) job.Spec {
				change(x)
				return plan(u, r)
			}
			x.unavailable(t, 1, 0)
		})
		t.Run("retry "+name, func(t *testing.T) {
			t.Parallel()

			x := newFollows(t, storeFails(job.ErrUnitBusy))
			x.store.onCreateFailure = func() { change(x) }
			x.unavailable(t, 1, 1)
		})
	}
}

// nthFailure fails call n of the authorizer with driver text.
type nthFailure struct {
	identity.Authorizer

	calls *atomic.Int64
	n     int64
}

func (a nthFailure) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if a.calls.Add(1) == a.n {
		return errFollowsRead
	}

	return a.Authorizer.Authorize(ctx, p, action, obj)
}

// TestFollowsOutageEachCheck fails each authorizer call of one start in turn.
// No call may give the text of its cause to the caller, and the log names it.
func TestFollowsOutageEachCheck(t *testing.T) {
	t.Parallel()

	var total atomic.Int64

	x := newFollows(t, func(c *job.ServiceConfig, _ *rig) {
		c.Authorizer = nthFailure{Authorizer: c.Authorizer, calls: &total, n: 0}
	})
	if _, _, err := job.StartFollows(t.Context(), x.svc, x.admission); err != nil {
		t.Fatalf("start with no failure: %v", err)
	}

	if total.Load() < 4 {
		t.Fatalf("one start made %d authorizer calls, want at least 4: admission, unit, spec, write", total.Load())
	}

	for n := int64(1); n <= total.Load(); n++ {
		var (
			calls atomic.Int64
			logs  bytes.Buffer
		)

		x := newFollows(t, func(c *job.ServiceConfig, _ *rig) {
			c.Authorizer = nthFailure{Authorizer: c.Authorizer, calls: &calls, n: n}
			c.Log = slog.New(slog.NewTextHandler(&logs, nil))
		})

		j, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
		checkFollowsOutage(t, err)
		if created || !reflect.ValueOf(j).IsZero() || calls.Load() != n {
			t.Fatalf("call %d of %d did not stop the start", n, total.Load())
		}
		planned := 0
		if n > 2 { // The name and the resolved unit precede the plan.
			planned = 1
		}
		x.checkRefusalEffects(t, planned, 0)

		if !strings.Contains(logs.String(), errFollowsRead.Error()) ||
			!strings.Contains(logs.String(), "trigger="+x.row.Trigger.ID) {
			t.Errorf("call %d of %d: no cause or no trigger in the log: %q", n, total.Load(), logs.String())
		}
	}
}

// TestFollowsReplayOutageEachCheck starts the same event again, and fails each
// authorizer call of the second start in turn. No call may give the text of its cause.
func TestFollowsReplayOutageEachCheck(t *testing.T) {
	t.Parallel()

	// again starts one event two times, and fails call n of the authorizer. It
	// returns the calls after each start, and the error of the second one.
	again := func(n int64) (int64, int64, error) {
		var calls atomic.Int64

		x := newFollows(t, func(c *job.ServiceConfig, _ *rig) {
			c.Authorizer = nthFailure{Authorizer: c.Authorizer, calls: &calls, n: n}
		})
		if _, _, err := job.StartFollows(t.Context(), x.svc, x.admission); err != nil {
			t.Fatalf("first start: %v", err)
		}

		first := calls.Load()
		_, _, err := job.StartFollows(t.Context(), x.svc, x.admission)

		return first, calls.Load(), err
	}

	first, last, err := again(0)
	if err != nil || last-first < 3 {
		t.Fatalf("second start: %d authorizer calls, error %v, want at least 3: admission, unit, job", last-first, err)
	}

	for n := first + 1; n <= last; n++ {
		if _, _, err := again(n); err == nil || !errors.Is(err, job.ErrFollowsUnavailable) ||
			err.Error() != job.ErrFollowsUnavailable.Error() {
			t.Errorf("call %d of %d: second start = %v", n-first, last-first, err)
		}
	}
}

// TestFollowsStoreOutage fails the lookup of the key, and then the read of the execution
// settings. The caller gets the fixed error, and the log has the cause.
func TestFollowsStoreOutage(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]rigOption{
		"key":      func(_ *job.ServiceConfig, r *rig) { r.store.keyErr = errFollowsRead },
		"settings": func(c *job.ServiceConfig, _ *rig) { c.Execution = failedExecution(errFollowsRead) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var logs bytes.Buffer

			x := newFollows(t, change, func(c *job.ServiceConfig, _ *rig) {
				c.Log = slog.New(slog.NewTextHandler(&logs, nil))
			})

			_, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
			if !errors.Is(err, job.ErrFollowsUnavailable) || err.Error() != job.ErrFollowsUnavailable.Error() ||
				created {
				t.Errorf("start = %v, created %v", err, created)
			}

			if !strings.Contains(logs.String(), errFollowsRead.Error()) {
				t.Errorf("no cause in the log: %q", logs.String())
			}
		})
	}
}

// TestFollowsRefusedSettings refuses the execution settings of an automatic start. The
// audit log gets one denied entry.
func TestFollowsRefusedSettings(t *testing.T) {
	t.Parallel()

	x := newFollows(t, func(c *job.ServiceConfig, _ *rig) { c.Execution = failedExecution(refusedExecution()) })

	_, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if _, ok := errors.AsType[*job.ExecutionRefusedError](err); !ok || created {
		t.Fatalf("start = %v, created %v, want a refusal of the settings", err, created)
	}

	if len(x.store.denials) != 1 || x.store.denials[0].Subject != x.service.Subject ||
		x.store.denials[0].Object != x.unit.String() || len(x.store.creates) != 0 {
		t.Errorf("denied entries = %+v, creates = %d", x.store.denials, len(x.store.creates))
	}
}

// TestFollowsRestoredAtTheCreate is the second of two starts at the same time: the
// lookup finds nothing, and the create gives a stored job that is not of this trigger.
func TestFollowsRestoredAtTheCreate(t *testing.T) {
	t.Parallel()

	x := newFollows(t)

	j, _, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if err != nil {
		t.Fatal(err)
	}

	j.StartedByID = "prn-other"
	x.store.keys[j.IdempotencyKey] = j
	x.store.hideKeys = true

	got, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if !errors.Is(err, job.ErrKeyConflict) || created || got.ID != "" {
		t.Errorf("start = %v, created %v, job %q, want a conflict", err, created, got.ID)
	}
}

// TestFollowsRefusalKinds holds the two other classes of a failed read.
func TestFollowsRefusalKinds(t *testing.T) {
	t.Parallel()

	x := newFollows(t)
	x.failure = fmt.Errorf("%w: %w", errFollowsRead, job.ErrInvalid)
	x.refused(t, 0, 0)

	var logs bytes.Buffer

	x = newFollows(t, func(c *job.ServiceConfig, _ *rig) { c.Log = slog.New(slog.NewTextHandler(&logs, nil)) })
	x.failure = context.Canceled

	j, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, job.ErrFollowsUnavailable) ||
		errors.Is(err, job.ErrCheckUnavailable) ||
		err.Error() != job.ErrFollowsUnavailable.Error()+": context canceled" ||
		created || !reflect.ValueOf(j).IsZero() || logs.Len() != 0 {
		t.Fatalf("canceled start = %v, created %v, log %q", err, created, logs.String())
	}
	x.checkRefusalEffects(t, 0, 0)
}

// TestFollowsJoinedCancellation holds the class of a cancellation that comes with
// another cause.
func TestFollowsJoinedCancellation(t *testing.T) {
	t.Parallel()

	x := newFollows(t)
	x.failure = errors.Join(context.Canceled, identity.ErrDenied)
	x.refused(t, 0, 0)

	for _, cause := range []error{job.ErrCheckUnavailable, job.ErrInvalid} {
		x = newFollows(t)
		x.failure = errors.Join(cause, context.Canceled)

		_, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
		if !errors.Is(err, context.Canceled) || !errors.Is(err, job.ErrFollowsUnavailable) ||
			errors.Is(err, job.ErrCheckUnavailable) || errors.Is(err, identity.ErrDenied) || created {
			t.Fatalf("canceled start with %v = %v, created %v", cause, err, created)
		}
		x.checkRefusalEffects(t, 0, 0)
	}
}

func TestFollowsReadDenied(t *testing.T) {
	t.Parallel()

	x := newFollows(t)
	x.failure = errors.Join(errFollowsRead, identity.ErrDenied)
	x.refused(t, 0, 0)
}

// TestFollowsRequestHash compares the hashes alone. A replay also compares the
// stored job, so a replay test passes when the hash misses an ID.
func TestFollowsRequestHash(t *testing.T) {
	t.Parallel()

	x := newFollows(t)
	req := x.plan(x.row.Key)
	base := job.TriggerRequestHash(req, "prn-build")

	if base == "" || job.TriggerRequestHash(req, "prn-build") != base {
		t.Fatal("the hash of one request is empty or changes")
	}

	if job.TriggerRequestHash(req, "prn-new") == base {
		t.Error("the hash does not hold the ID of the service")
	}

	req.Unit = req.Unit.WithUnitID("unt-new")
	if job.TriggerRequestHash(req, "prn-build") == base {
		t.Error("the hash does not hold the ID of the unit")
	}
}

func TestFollowsPlanner(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*job.Spec){
		"operation": func(s *job.Spec) { s.Operation = job.OperationApply },
		"purpose":   func(s *job.Spec) { s.Purpose = "other" },
		"unit":      func(s *job.Spec) { s.Unit = mustUnit("acme", "other").WithUnitID(s.Unit.UnitID()) },
		"unit ID":   func(s *job.Spec) { s.Unit = s.Unit.WithUnitID("unt-other") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			x := newFollows(t)
			plan := x.planner.spec
			x.planner.spec = func(u identity.Object, r *job.StartRequest) job.Spec {
				spec := plan(u, r)
				change(&spec)

				return spec
			}
			asked := 0
			x.planner.spec = countAsked(x, x.planner.spec, &asked)

			_, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
			if !errors.Is(err, job.ErrInvalid) || created {
				t.Fatalf("start with a changed plan = %v, created %v", err, created)
			}

			if len(x.authz.asked) != asked {
				t.Error("the changed plan reached the authorizer")
			}

			x.checkRefusalEffects(t, 1, 0)
		})
	}
}

type followsSpec = func(identity.Object, *job.StartRequest) job.Spec

// countAsked stores the number of authorizer calls before the plan returns.
func countAsked(x *followsFixture, plan followsSpec, asked *int) followsSpec {
	return func(u identity.Object, r *job.StartRequest) job.Spec {
		*asked = len(x.authz.asked)

		return plan(u, r)
	}
}

// TestFollowsPlannerInput lets the planner change its input. The stored job
// keeps the request that the server selected.
func TestFollowsPlannerInput(t *testing.T) {
	t.Parallel()

	x := newFollows(t)
	plan := x.planner.spec
	x.planner.spec = func(u identity.Object, r *job.StartRequest) job.Spec {
		spec := plan(u, r)
		r.Reason, r.IdempotencyKey, r.Trigger.ID = "changed", "changed", "trg-changed"

		return spec
	}

	j, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if err != nil || !created {
		t.Fatalf("start = created %v, %v", created, err)
	}

	x.checkPlan(t, &j)

	// The key did not change either, so a second delivery finds the job.
	x.planner.spec = plan

	again, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if err != nil || created || again.ID != j.ID {
		t.Fatalf("second start = job %q, created %v, %v, want job %q", again.ID, created, err, j.ID)
	}
}

func TestFollowsGates(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		change func(*svcGates)
		want   error
	}{
		"enforced": {func(g *svcGates) { g.enforced = make([]job.EnforcedGate, 1) }, job.ErrGateEnforced},
		"failed":   {func(g *svcGates) { g.err = errFollowsRead }, job.ErrFollowsUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			x := newFollows(t)
			tt.change(x.gates)

			_, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
			if !errors.Is(err, tt.want) || errors.Is(err, errFollowsRead) || created {
				t.Fatalf("start under a gate = %v, created %v", err, created)
			}

			if errors.Is(err, job.ErrCheckUnavailable) != (x.gates.err != nil) {
				t.Fatal("only a failed gate read should match ErrCheckUnavailable")
			}
			x.checkRefusalEffects(t, 1, 0)
		})
	}
}

// resolvedDenier denies each action on a unit that has its stable ID. So the
// admission passes, and the check of the resolved unit must refuse.
type resolvedDenier struct{ identity.Authorizer }

func (d resolvedDenier) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if obj.UnitID() != "" {
		return identity.ErrDenied
	}

	return d.Authorizer.Authorize(ctx, p, action, obj)
}

func TestFollowsResolvedGrant(t *testing.T) {
	t.Parallel()

	x := newFollows(t, func(c *job.ServiceConfig, _ *rig) { c.Authorizer = resolvedDenier{c.Authorizer} })

	_, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if !errors.Is(err, identity.ErrDenied) || created {
		t.Fatalf("start = %v, created %v", err, created)
	}

	x.checkRefusalEffects(t, 0, 0)
}

// TestFollowsSpecGrant removes the grant while the planner runs. The check of
// the spec must refuse before the gates are read.
func TestFollowsSpecGrant(t *testing.T) {
	t.Parallel()

	x := newFollows(t)
	plan := x.planner.spec
	x.planner.spec = func(u identity.Object, r *job.StartRequest) job.Spec {
		x.authz.denied = x.service.Subject

		return plan(u, r)
	}

	_, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if !errors.Is(err, identity.ErrDenied) || created || len(x.gates.asked) != 0 {
		t.Fatalf("start = %v, created %v, %d reads of the gates", err, created, len(x.gates.asked))
	}

	x.checkRefusalEffects(t, 1, 0)
}

func TestFollowsReservedFirst(t *testing.T) {
	t.Parallel()

	x := newFollows(t)
	x.service.Subject = identity.NamespaceServicePrefix + "other"
	x.admission.Subject = x.service.Subject
	x.refused(t, 0, 0)

	if len(x.authz.asked) != 0 || x.reads != 0 {
		t.Fatal("a reserved subject reached the authorizer or the evidence")
	}
}

// TestFollowsUnitEvidence calls the check of the evidence alone, because the
// resolution of the unit refuses these objects too.
func TestFollowsUnitEvidence(t *testing.T) {
	t.Parallel()

	for name, unit := range map[string]identity.Object{
		"no stable ID": mustUnit("acme", "web"),
		"namespace":    identity.NamespaceObject("acme"),
	} {
		x := newFollows(t)
		x.row.Unit = unit
		x.admission.Expected = x.row

		if err := job.CheckFollows(t.Context(), x.admission); !errors.Is(err, identity.ErrDenied) || x.reads != 0 {
			t.Errorf("%s: check = %v after %d reads, want a denial before a read", name, err, x.reads)
		}
	}
}
