package job_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
)

// TestFollowsErrorsHoldNoDriverText proves that each port that fails during an automatic
// start gives the caller a class and a fixed text, and that the log has the cause.
//
// Guard under test: followsError.
func TestFollowsErrorsHoldNoDriverText(t *testing.T) {
	t.Parallel()

	wrapped := func(class error) error { return fmt.Errorf("%w: %w", class, errDriver) }

	for name, tt := range map[string]struct {
		change func(x *followsFixture)
		want   error
	}{
		"the store":          {func(x *followsFixture) { x.store.createErrs = []error{errDriver} }, job.ErrFollowsUnavailable},
		"the key lookup":     {func(x *followsFixture) { x.store.keyErr = errDriver }, job.ErrFollowsUnavailable},
		"the planner":        {func(x *followsFixture) { x.planner.err = errDriver }, job.ErrFollowsUnavailable},
		"the policy":         {func(x *followsFixture) { x.decider.err = errDriver }, job.ErrFollowsUnavailable},
		"a denied policy":    {denyWithDriverText, job.ErrPolicyDenied},
		"a refused plan":     {func(x *followsFixture) { x.planner.err = wrapped(job.ErrUnsupported) }, job.ErrUnsupported},
		"a refused request":  {func(x *followsFixture) { x.store.createErrs = []error{wrapped(job.ErrInvalid)} }, job.ErrInvalid},
		"a limit of the job": {func(x *followsFixture) { x.store.createErrs = []error{wrapped(job.ErrLimit)} }, job.ErrLimit},
		"a check that did not answer": {func(x *followsFixture) {
			x.store.createErrs = []error{errors.Join(job.ErrInvalid, job.ErrCheckUnavailable, errDriver)}
		}, job.ErrFollowsUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var log bytes.Buffer

			x, _ := newCodeFollows(t, func(c *job.ServiceConfig, _ *rig) {
				c.Log = slog.New(slog.NewTextHandler(&log, nil))
			})
			tt.change(x)

			j, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
			if !errors.Is(err, tt.want) || created || j.ID != "" {
				t.Fatalf("start = the job %q, created %v, %v; want %v", j.ID, created, err, tt.want)
			}

			if errors.Is(err, errDriver) || strings.Contains(err.Error(), driverText) {
				t.Errorf("the error has the text of the driver: %v", err)
			}

			if !strings.Contains(log.String(), driverText) {
				t.Error("the log does not have the cause")
			}
		})
	}
}

func denyWithDriverText(x *followsFixture) {
	x.decider.decision.Allow, x.decider.decision.Reason = false, errDriver.Error()
}

// TestFollowsErrorsKeepTheRecord proves that the caller of an automatic start learns the
// action and the unit of a refusal, and that a refusal with a denial entry says so. The
// caller then writes exactly one entry.
func TestFollowsErrorsKeepTheRecord(t *testing.T) {
	t.Parallel()

	x := newFollows(t)
	x.store.createErrs = []error{fmt.Errorf("%w: %w", &job.FrozenError{Freeze: "frz-1"}, errDriver)}

	_, _, err := job.StartFollows(t.Context(), x.svc, x.admission)

	if e, ok := errors.AsType[*job.FrozenError](err); !ok || e.Freeze != "frz-1" || errors.Is(err, errDriver) {
		t.Errorf("start in a freeze = %v, want the freeze and no text of the driver", err)
	}

	if e, ok := errors.AsType[*job.StartRefusalError](err); !ok || e.Action != job.ActionUnitRunPlan ||
		e.Object.String() != x.unit.String() {
		t.Errorf("start in a freeze = %#v, want the action and the unit", err)
	}

	if _, ok := errors.AsType[*job.DenialRecordedError](err); !ok || len(x.store.denials) != 1 {
		t.Errorf("the refusal is marked %v with %d entries, want the mark and one entry", ok, len(x.store.denials))
	}
}

// TestFollowsUsesItsOwnCacheBypass proves that an automatic start runs under the function
// that its caller gives, and does not rely on the bypass of the job service.
func TestFollowsUsesItsOwnCacheBypass(t *testing.T) {
	t.Parallel()

	type mark struct{}

	x := newFollows(t)
	x.admission.WithoutRequestCache = func(ctx context.Context) context.Context {
		return context.WithValue(ctx, mark{}, true)
	}

	read, marked := x.admission.Read, 0
	x.admission.Read = func(ctx context.Context) (job.FollowsClaim, job.FollowsService, error) {
		if ctx.Value(mark{}) != nil {
			marked++
		}

		return read(ctx)
	}

	if _, _, err := job.StartFollows(t.Context(), x.svc, x.admission); err != nil {
		t.Fatal(err)
	}

	if x.reads == 0 || marked != x.reads {
		t.Errorf("%d of %d reads of the evidence used the function of the caller", marked, x.reads)
	}
}

// TestFollowsErrorsKeepEachRefusal proves that the caller of an automatic start can tell
// each refusal from an outage, also when the error has the text of a driver.
func TestFollowsErrorsKeepEachRefusal(t *testing.T) {
	t.Parallel()

	unit := mustUnit("acme", "web")

	for _, refusal := range []error{
		job.ErrKeyConflict, runner.ErrPoolRequired, job.ErrUnsupported, job.ErrFrozen, job.ErrFreezeDamaged,
		job.ErrTooManyFreezes, job.ErrLocked, job.ErrPolicyDenied, job.ErrGateEnforced, job.ErrAgentDenied, job.ErrLimit,
		job.ErrUnitBusy, job.ErrUnitGone, job.ErrInvalid,
		&job.BusyError{Holder: "job-1", Unit: unit},
		&job.GateError{Gates: []job.EnforcedGate{{Scope: "ns:acme", ID: "gate-1", Point: "change.propose"}}},
	} {
		t.Run(fmt.Sprintf("%T %v", refusal, refusal), func(t *testing.T) {
			t.Parallel()

			x := newFollows(t)
			x.planner.err = fmt.Errorf("%w: %w", refusal, errDriver)

			_, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
			if !errors.Is(err, refusal) || errors.Is(err, job.ErrFollowsUnavailable) || created {
				t.Errorf("start = created %v, %v; want %v", created, err, refusal)
			}

			if errors.Is(err, errDriver) || strings.Contains(err.Error(), driverText) {
				t.Errorf("the error has the text of the driver: %v", err)
			}
		})
	}
}

// TestFollowsErrorsLogALostRecord proves that the log has the cause when the denial entry
// of a freeze could not be written, and that the error then has no mark of an entry.
func TestFollowsErrorsLogALostRecord(t *testing.T) {
	t.Parallel()

	var log bytes.Buffer

	x := newFollows(t, func(c *job.ServiceConfig, _ *rig) { c.Log = slog.New(slog.NewTextHandler(&log, nil)) })
	x.store.createErrs = []error{&job.FrozenError{Freeze: "frz-1"}}
	x.store.denyErr = errDriver

	_, _, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if _, marked := errors.AsType[*job.DenialRecordedError](err); marked || !errors.Is(err, job.ErrFrozen) {
		t.Errorf("start = %#v, want ErrFrozen and no mark", err)
	}

	if !strings.Contains(log.String(), driverText) {
		t.Error("the log does not have the failure of the entry")
	}
}

// TestStartMarksTheRecordedRefusalOfTheStore proves that a refusal of the store as not
// valid says that it has its denial entry, for a direct and for an automatic start.
func TestStartMarksTheRecordedRefusalOfTheStore(t *testing.T) {
	t.Parallel()

	x := newFollows(t)
	x.store.createErrs = []error{job.ErrInvalid, job.ErrInvalid}

	_, _, direct := x.svc.StartOnce(t.Context(), actorOf("ada"), x.plan(""))
	_, _, follows := job.StartFollows(t.Context(), x.svc, x.admission)

	for name, err := range map[string]error{"direct": direct, "follows": follows} {
		if _, ok := errors.AsType[*job.DenialRecordedError](err); !ok || !errors.Is(err, job.ErrInvalid) {
			t.Errorf("the %s start = %v, want ErrInvalid with the mark", name, err)
		}
	}

	if len(x.denials.entries) != 2 {
		t.Errorf("%d denial entries, want 2", len(x.denials.entries))
	}
}
