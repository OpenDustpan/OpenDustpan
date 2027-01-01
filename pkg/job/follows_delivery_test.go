package job_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/source"
)

func (x *followsFixture) deliveryFailure(t *testing.T, want error) {
	t.Helper()
	j, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if !errors.Is(err, want) || err.Error() != want.Error() || errors.Is(err, errFollowsRead) || created ||
		!reflect.ValueOf(j).IsZero() {
		t.Fatalf("start = %v, created %v, job %q, want only %v", err, created, j.ID, want)
	}
}

func TestFollowsCheckDeliveryFirst(t *testing.T) {
	t.Parallel()
	for _, want := range []error{job.ErrDeliveryLost, job.ErrDeliveryExpired, namespace.ErrFenced, context.Canceled} {
		t.Run(want.Error(), func(t *testing.T) {
			t.Parallel()
			var units followsUnits
			x, p := newCodeFollows(
				t,
				func(c *job.ServiceConfig, _ *rig) { units.UnitResolver = c.Units; c.Units = &units },
			)
			p.onKey = func() { t.Fatal("read the key") }
			checks := 0
			x.admission.CheckDelivery = func(_ context.Context, fence namespace.Fence, claim job.FollowsClaim) error {
				checks++
				if fence != x.admission.Fence || claim != x.row {
					t.Fatal("wrong delivery")
				}
				return errors.Join(want, errFollowsRead)
			}
			x.deliveryFailure(t, want)
			if checks != 1 || len(x.authz.asked) != 0 || units.reads != 0 || x.reads != 0 || len(x.ids.asked) != 0 {
				t.Fatal("the start did not stop at the delivery check")
			}
			x.checkRefusalEffects(t, 0, 0)
		})
	}
}

func TestFollowsDeliveryProof(t *testing.T) {
	t.Parallel()
	x := newFollows(t)
	x.admission.CheckDelivery = nil
	x.denials.appendErr = errFollowsRead
	x.deliveryFailure(t, job.ErrDeliveryProof)
	x.denials.appendErr = nil
	x.admission.CheckDelivery = func(context.Context, namespace.Fence, job.FollowsClaim) error {
		return errors.Join(job.ErrDeliveryProof, errFollowsRead)
	}
	x.deliveryFailure(t, job.ErrDeliveryProof)
	x.deliveryFailure(t, job.ErrDeliveryProof)
	if len(x.denials.entries) != 1 || x.denials.fences[0] != x.admission.Fence {
		t.Fatal("want one fenced denial after the failed append")
	}
	x.checkProofEntry(t, "trigger.delivery-proof (1 suppressed)")
	pending := x.admission.Limiter.Drain()
	if len(pending) != 1 || pending[0].Suppressed != 1 || pending[0].Key.Scope != x.admission.Fence.Namespace {
		t.Fatal("wrong count")
	}
	if len(x.authz.asked) != 0 || x.reads != 0 || x.planner.calls != 0 || len(x.store.creates) != 0 {
		t.Fatal("used an unproved delivery")
	}
}

func (x *followsFixture) checkProofEntry(t *testing.T, reason string) {
	t.Helper()
	e := x.denials.entries[0]
	ns := x.admission.Fence.Namespace
	if e.Validate() != nil || e.Subject != "system" || e.Namespace != ns ||
		e.Object != identity.NamespaceObject(ns).String() ||
		e.Outcome != audit.OutcomeDenied ||
		e.Reason != reason ||
		e.ObjectID != "" ||
		e.JobID != "" ||
		len(e.Changes) != 0 {
		t.Fatalf("wrong denial: %+v", e)
	}
}

func TestFollowsDeliveryScope(t *testing.T) {
	t.Parallel()
	x := newFollows(t)
	x.admission.Fence.Namespace = "other"
	x.deliveryFailure(t, job.ErrDeliveryProof)
	if len(x.denials.entries) != 1 || len(x.authz.asked) != 0 {
		t.Fatal("want only the proof denial")
	}
	x.checkProofEntry(t, "trigger.delivery-proof")
}

func TestFollowsDeliveryWithoutLimiter(t *testing.T) {
	t.Parallel()
	x := newFollows(t)
	x.admission.Limiter = nil
	x.unavailable(t, 0, 0)
}

func TestFollowsDeliveryBeforeWrite(t *testing.T) {
	t.Parallel()
	for _, retry := range []bool{false, true} {
		x := newFollows(t, storeFails(job.ErrUnitBusy))
		lost := false
		x.admission.CheckDelivery = func(context.Context, namespace.Fence, job.FollowsClaim) error {
			if lost {
				return job.ErrDeliveryLost
			}
			return nil
		}
		attempts := 0
		if retry {
			attempts = 1
			x.store.onCreateFailure = func() { lost = true }
		} else {
			plan := x.planner.spec
			x.planner.spec = func(u identity.Object, r *job.StartRequest) job.Spec { lost = true; return plan(u, r) }
		}
		x.deliveryFailure(t, job.ErrDeliveryLost)
		x.checkRefusalEffects(t, 1, attempts)
	}
}

func TestFollowsDeliveryReplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		replay         bool
		at             string
		lookups, plans int
	}{
		{"before lookup", true, "read", 0, 0},
		{"during replay", true, "key", 1, 0},
		{"during miss", false, "key", 1, 0},
		{"before source lookup", false, "plan", 1, 1},
		{"during second miss", false, "second", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			filters := 0
			x, p := newCodeFollows(t, func(c *job.ServiceConfig, _ *rig) {
				filter := c.SourceFilter
				c.SourceFilter = func(ctx context.Context, ns namespace.Name) (source.Filter, error) {
					filters++
					return filter(ctx, ns)
				}
			})
			if tc.replay {
				x.seedReplay(t)
			}
			calls, asked, fetched := x.planner.calls, len(p.asked), len(p.fetched)
			filters = 0
			lookups := 0
			x.loseDeliveryAt(p, tc.at, &lookups)
			x.deliveryFailure(t, job.ErrDeliveryLost)
			if lookups != tc.lookups || x.planner.calls-calls != tc.plans {
				t.Errorf(
					"lookups = %d, want %d, plans = %d, want %d",
					lookups,
					tc.lookups,
					x.planner.calls-calls,
					tc.plans,
				)
			}
			if filters != 0 || len(p.asked) != asked || len(p.fetched) != fetched || len(x.denials.entries) != 0 {
				t.Fatalf("after claim loss: %d filter reads, %d Git requests, %d fetches, %d denials",
					filters, len(p.asked)-asked, len(p.fetched)-fetched, len(x.denials.entries))
			}
		})
	}
}

func TestFollowsDeliveryOutage(t *testing.T) {
	t.Parallel()
	x := newFollows(t)
	check := x.admission.CheckDelivery
	x.admission.CheckDelivery = func(context.Context, namespace.Fence, job.FollowsClaim) error {
		return errors.Join(job.ErrCheckUnavailable, job.ErrDeliveryProof, errFollowsRead)
	}
	x.unavailable(t, 0, 0)
	x.admission.CheckDelivery = check
	if _, created, err := job.StartFollows(t.Context(), x.svc, x.admission); err != nil || !created {
		t.Fatalf("later start = %v, %v", created, err)
	}
}

func TestFollowsDeliveryFence(t *testing.T) {
	t.Parallel()
	x := newFollows(t)
	x.admission.Fence.FailoverVersion++
	x.deliveryFailure(t, namespace.ErrFenced)
	x.checkRefusalEffects(t, 1, 0)
}

func (x *followsFixture) loseDeliveryAt(p *codePorts, at string, lookups *int) {
	lost := false
	read := x.admission.Read
	x.admission.Read = func(ctx context.Context) (job.FollowsClaim, job.FollowsService, error) {
		lost = lost || at == "read"
		return read(ctx)
	}
	plan := x.planner.spec
	x.planner.spec = func(u identity.Object, r *job.StartRequest) job.Spec {
		lost = lost || at == "plan"
		return plan(u, r)
	}
	p.onKey = func() {
		(*lookups)++
		lost = lost || at == "key" || (at == "second" && *lookups == 2)
	}
	x.admission.CheckDelivery = func(context.Context, namespace.Fence, job.FollowsClaim) error {
		if lost {
			return job.ErrDeliveryLost
		}
		return nil
	}
}

func (x *followsFixture) seedReplay(t *testing.T) {
	t.Helper()
	if _, created, err := job.StartFollows(t.Context(), x.svc, x.admission); err != nil || !created {
		t.Fatalf("first start = %v, created %v", err, created)
	}
}
