package job_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
)

var errFollowsRead = errors.New("canary")

type followsFixture struct {
	*rig

	limiter   *denylimit.Limiter
	admission job.FollowsAdmission
	row       job.FollowsClaim
	service   principal.Principal
	ids       fakePrincipalIDs
	reads     int
	failure   error
}

func newFollows(t *testing.T, opts ...rigOption) *followsFixture {
	t.Helper()
	var x followsFixture
	x.ids.id = "prn-build"
	x.rig = newRig(t, append(opts, func(c *job.ServiceConfig, _ *rig) { c.Principals = &x.ids })...)
	x.row = job.FollowsClaim{
		Kind:    "follows",
		Enabled: true,
		Trigger: job.TriggerRef{ID: "trg-build", Saver: "user:saver"},
		Unit:    x.unit,
		RunAsID: x.ids.id,
		Key:     "trigger:trg-build:upstream:version-1",
		Reason:  "trigger trg-build (follows): unit unt-source applied",
	}
	x.service = principaltest.AsNamespaceService(principal.Principal{
		ID:          x.ids.id,
		Subject:     "build",
		DisplayName: "Build",
		Kind:        principal.KindService,
		Source:      principal.SourceLocal,
		Namespace:   x.unit.Namespace(),
		CreatedAt:   x.now,
		UpdatedAt:   x.now,
		DisabledAt:  time.Time{},
		GroupCount:  0,
		BreakGlass:  false,
	})
	x.limiter = denylimit.New(
		denylimit.Config{
			Window:              0,
			MaxKeys:             0,
			MaxFlush:            0,
			MaxKeysPerPrincipal: 0,
			Now:                 func() time.Time { return x.now },
		},
	)
	x.admission = job.FollowsAdmission{
		Fence:               namespace.Fence{Namespace: x.unit.Namespace(), FailoverVersion: 3},
		CheckDelivery:       func(context.Context, namespace.Fence, job.FollowsClaim) error { return nil },
		LimitProofDenial:    x.limiter.RecordDeliveryProofDenial,
		WithoutRequestCache: access.WithoutRequestCache,
		Expected:            x.row,
		Subject:             x.service.Subject,
		Read:                x.read,
	}
	return &x
}

func (x *followsFixture) read(context.Context) (job.FollowsClaim, job.FollowsService, error) {
	x.reads++
	p := &x.service
	return x.row, job.FollowsService{
		ID:         p.ID,
		Subject:    p.Subject,
		Namespace:  p.Namespace,
		Service:    p.Kind == principal.KindService,
		NonBuiltin: p.Source != principal.SourceBuiltin,
		Enabled:    p.DisabledAt.IsZero(),
		Valid:      p.Validate() == nil,
	}, x.failure
}

func TestFollowsPlan(t *testing.T) {
	t.Parallel()
	x := newFollows(t)
	j, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if err != nil || !created {
		t.Fatalf("start = %v, created %v", err, created)
	}
	x.checkPlan(t, &j)
}

func (x *followsFixture) checkPlan(t *testing.T, j *job.Job) {
	t.Helper()
	if j.StartedByID != x.row.RunAsID || j.StartedBy != x.service.Subject || j.Source != job.SourceTrigger ||
		j.Trigger == nil ||
		*j.Trigger != x.row.Trigger ||
		j.Spec.Unit != x.unit ||
		j.Spec.Operation != job.OperationPlan ||
		j.Spec.Executor != job.ExecutorRunner {
		t.Fatal("wrong job identity or plan")
	}
	x.checkAudit(t, j)
}

func (x *followsFixture) checkAudit(t *testing.T, j *job.Job) {
	t.Helper()
	call := x.store.creates[0]
	if call.dispatch == nil || len(call.entries) != 1 || call.entries[0].Subject != j.StartedBy ||
		call.entries[0].Reason != x.row.Reason || call.entries[0].Namespace != x.unit.Namespace() {
		t.Fatal("wrong dispatch or audit")
	}
}

func TestFollowsReplay(t *testing.T) {
	t.Parallel()
	x := newFollows(t)
	j, _, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if err != nil {
		t.Fatal(err)
	}
	replay, fresh, replayErr := job.StartFollows(t.Context(), x.svc, x.admission)
	if replayErr != nil || fresh || replay.ID != j.ID {
		t.Fatalf("replay = %v, created %v", replayErr, fresh)
	}
	// A service that is removed and made again is another principal with another
	// subject. A key belongs to its subject, so the new service never gets the
	// job of the old one.
	x.service.ID = "prn-new"
	x.service.Subject = principal.NamespaceSubjectPrefix + x.service.ID
	x.admission.Subject = x.service.Subject
	x.ids.id = x.service.ID
	x.row.RunAsID = x.service.ID
	x.admission.Expected = x.row
	second, fresh, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if err != nil || !fresh || second.StartedByID != x.row.RunAsID {
		t.Fatalf("replacement = %v, created %v, started by %q", err, fresh, second.StartedByID)
	}
}

func (x *followsFixture) refused(t *testing.T, planned, attempts int) {
	t.Helper()
	x.refusedWithContext(t.Context(), t, planned, attempts)
}

func (x *followsFixture) refusedWithContext(ctx context.Context, t *testing.T, planned, attempts int) {
	t.Helper()
	j, created, err := job.StartFollows(ctx, x.svc, x.admission)
	if !errors.Is(err, identity.ErrDenied) || err.Error() != identity.ErrDenied.Error() || created ||
		errors.Is(err, job.ErrCheckUnavailable) || errors.Is(err, job.ErrFollowsUnavailable) ||
		!reflect.ValueOf(j).IsZero() {
		t.Fatalf("refusal = %v, created %v, job %q", err, created, j.ID)
	}
	x.checkRefusalEffects(t, planned, attempts)
}

func (r *rig) checkRefusalEffects(t *testing.T, planned, attempts int) {
	t.Helper()
	if r.planner.calls != planned || len(r.store.applies) != 0 {
		t.Fatal("unexpected planner or apply call")
	}
	if len(r.store.creates) != attempts || len(r.store.jobs) != 0 || len(r.store.keys) != 0 ||
		len(r.store.denials) != 0 ||
		len(r.denials.entries) != 0 {
		t.Fatal("unexpected write or duplicate audit")
	}
}

func TestFollowsEvidence(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*followsFixture){
		"malformed ID": func(x *followsFixture) {
			x.row.RunAsID = "Bad ID"
			x.service.ID = x.row.RunAsID
			x.ids.id = x.service.ID
			x.admission.Expected = x.row
		},
		"reserved": func(x *followsFixture) {
			x.service.Subject = identity.NamespaceServicePrefix + "other"
			x.admission.Subject = x.service.Subject
		},
		"no cache bypass": func(x *followsFixture) { x.admission.WithoutRequestCache = nil },
		"no reader":       func(x *followsFixture) { x.admission.Read = nil },
		"disabled":        func(x *followsFixture) { x.row.Enabled = false; x.admission.Expected = x.row },
		"manual":          func(x *followsFixture) { x.row.Kind = "manual"; x.admission.Expected = x.row },
		"invalid trigger": func(x *followsFixture) { x.row.Trigger.ID = "Bad ID"; x.admission.Expected = x.row },
		"trigger":         func(x *followsFixture) { x.row.Trigger.ID = "trg-other" },
		"saver":           func(x *followsFixture) { x.row.Trigger.Saver = "user:other" },
		"event":           func(x *followsFixture) { x.row.Key = "other" },
		"missing key":     func(x *followsFixture) { x.row.Key = ""; x.admission.Expected = x.row },
		"unit":            func(x *followsFixture) { x.row.Unit = x.unit.WithUnitID("unt-other") },
		"namespace":       func(x *followsFixture) { x.row.Unit = mustUnit("other", "web").WithUnitID(x.unit.UnitID()) },
		"resolved unit":   func(x *followsFixture) { x.row.Unit = x.unit.WithUnitID("unt-replaced"); x.admission.Expected = x.row },
		"selection":       func(x *followsFixture) { x.row.RunAsID = "prn-other" },
		"service ID": func(x *followsFixture) {
			x.service.ID = "prn-other"
			x.service.Subject = principal.NamespaceSubjectPrefix + x.service.ID
			x.admission.Subject = x.service.Subject
		},
		"subject": func(x *followsFixture) {
			x.admission.Subject = principal.NamespaceSubjectPrefix + "prn-other"
		},
		"service namespace": func(x *followsFixture) { x.service.Namespace = "other" },
		"person":            func(x *followsFixture) { x.service.Kind = principal.KindPerson },
		"builtin":           func(x *followsFixture) { x.service.Source = principal.SourceBuiltin },
		"disabled service":  func(x *followsFixture) { x.service.DisabledAt = x.now },
		"invalid service":   func(x *followsFixture) { x.service.DisplayName = "bad\nname" },
		"reused subject":    func(x *followsFixture) { x.ids.id = "prn-new" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newFollows(t)
			change(x)
			x.refused(t, 0, 0)
		})
	}
}

type followsUnits struct {
	job.UnitResolver

	reads int
}

func (u *followsUnits) Unit(context.Context, identity.Object) (identity.Object, error) {
	u.reads++
	return identity.Object{}, errFollowsRead
}

func TestFollowsBeforeReads(t *testing.T) {
	t.Parallel()
	var units followsUnits
	x := newFollows(t, func(c *job.ServiceConfig, _ *rig) {
		units.UnitResolver = c.Units
		c.Units = &units
	})
	x.authz.denied = x.service.Subject
	x.refused(t, 0, 0)
	if units.reads != 0 || x.reads != 0 || len(x.ids.asked) != 0 {
		t.Fatal("read protected evidence")
	}
}

func TestFollowsUnitFailure(t *testing.T) {
	t.Parallel()
	for _, failure := range []error{
		errFollowsRead, errors.Join(job.ErrNotFound, job.ErrCheckUnavailable, errFollowsRead),
	} {
		x := newFollows(t, func(c *job.ServiceConfig, _ *rig) {
			c.Units = svcUnits{err: failure, unit: identity.Object{}, other: nil, byID: nil}
		})
		x.unavailable(t, 0, 0)
	}
}

func TestFollowsWrite(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*followsFixture){
		"disabled": func(x *followsFixture) { x.row.Enabled = false },
		"service":  func(x *followsFixture) { x.service.DisabledAt = x.now },
		"subject":  func(x *followsFixture) { x.ids.id = "prn-new" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newFollows(t)
			plan := x.planner.spec
			x.planner.spec = func(u identity.Object, r *job.StartRequest) job.Spec { change(x); return plan(u, r) }
			x.refused(t, 1, 0)
		})
		t.Run("retry "+name, func(t *testing.T) {
			t.Parallel()
			x := newFollows(t, storeFails(job.ErrUnitBusy))
			x.store.onCreateFailure = func() { change(x) }
			x.refused(t, 1, 1)
		})
	}
}

func TestFollowsGeneric(t *testing.T) {
	t.Parallel()
	for _, ref := range []*job.TriggerRef{nil, {ID: "trg-build", Saver: "user:saver"}} {
		x := newFollows(t)
		a := actorOf(x.service.Subject)
		a.Principal.Kind = identity.KindService
		a.Principal.Credential = identity.CredentialServer
		req := x.plan(x.row.Key)
		req.Source = job.SourceTrigger
		req.Trigger = ref
		j, created, err := x.svc.StartOnce(t.Context(), a, req)
		if !errors.Is(err, job.ErrInvalid) ||
			err.Error() != job.ErrInvalid.Error()+": an automatic trigger requires server admission" ||
			created ||
			len(x.authz.asked) != 0 {
			t.Fatalf("generic = %v, created %v", err, created)
		}
		if !reflect.ValueOf(j).IsZero() {
			t.Fatal("returned job on refusal")
		}
		x.checkRefusalEffects(t, 0, 0)
	}
}

func TestFollowsRetryGrant(t *testing.T) {
	t.Parallel()
	x := newFollows(t, storeFails(job.ErrUnitBusy))
	x.store.onCreateFailure = func() { x.authz.denied = x.service.Subject }
	x.refused(t, 1, 1)
	if x.reads != 2 || len(x.ids.asked) != 2 {
		t.Fatal("read evidence after revocation")
	}
}

func TestFollowsExecutor(t *testing.T) {
	t.Parallel()
	x := newFollows(t)
	plan := x.planner.spec
	x.planner.spec = func(u identity.Object, r *job.StartRequest) job.Spec {
		spec := plan(u, r)
		spec.Executor = job.ExecutorWriteBack
		return spec
	}
	x.refused(t, 1, 0)
}

func TestFollowsRestored(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*job.Job){
		"source":    func(j *job.Job) { j.Source = job.SourceAPI },
		"subject":   func(j *job.Job) { j.StartedBy = "svc:other" },
		"owner":     func(j *job.Job) { j.StartedByID = "prn-other" },
		"missing":   func(j *job.Job) { j.Trigger = nil },
		"trigger":   func(j *job.Job) { j.Trigger = &job.TriggerRef{ID: "trg-other", Saver: j.Trigger.Saver} },
		"unit":      func(j *job.Job) { j.Spec.Unit = j.Spec.Unit.WithUnitID("unt-other") },
		"namespace": func(j *job.Job) { j.Spec.Unit = mustUnit("other", "web").WithUnitID(j.Spec.Unit.UnitID()) },
		"operation": func(j *job.Job) { j.Spec.Operation = job.OperationApply },
		"executor":  func(j *job.Job) { j.Spec.Executor = job.ExecutorWriteBack },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newFollows(t)
			j, _, err := job.StartFollows(t.Context(), x.svc, x.admission)
			if err != nil {
				t.Fatal(err)
			}
			change(&j)
			x.store.keys[j.IdempotencyKey] = j
			got, fresh, err := job.StartFollows(t.Context(), x.svc, x.admission)
			if !errors.Is(err, job.ErrKeyConflict) || fresh || !reflect.ValueOf(got).IsZero() ||
				len(x.store.jobs) != 1 || len(x.store.denials) != 0 || len(x.denials.entries) != 0 {
				t.Fatalf("replay = %v, created %v", err, fresh)
			}
		})
	}
}

// A reader can return inconsistent facts. Check each positive assertion
// separately, even when full principal validation would also reject the row.
func TestFollowsServiceFacts(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*job.FollowsService){
		"kind":     func(p *job.FollowsService) { p.Service = false },
		"builtin":  func(p *job.FollowsService) { p.NonBuiltin = false },
		"disabled": func(p *job.FollowsService) { p.Enabled = false },
		"invalid":  func(p *job.FollowsService) { p.Valid = false },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newFollows(t)
			x.admission.Read = func(ctx context.Context) (job.FollowsClaim, job.FollowsService, error) {
				row, p, err := x.read(ctx)
				change(&p)
				return row, p, err
			}
			x.refused(t, 0, 0)
		})
	}
}
