package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errFilters is the failure of the source filters in these tests.
var errFilters = errors.New("filters down")

// fixedRef answers whether each ref is protected.
type fixedRef struct {
	protected bool
	err       error
}

func (f fixedRef) RefProtected(context.Context, namespace.Name, string) (bool, error) {
	return f.protected, f.err
}

// fixedGates answers the same enforced gates for each unit.
type fixedGates []job.EnforcedGate

func (f fixedGates) enforcedAt(
	context.Context, identity.Object, ...gate.DecisionPoint,
) ([]job.EnforcedGate, error) {
	return f, nil
}

// TestJobProfileOpenerChecksAgain changes the state of the server after the start
// of a job, one condition at a time, and proves that the open refuses it. The job
// itself is the same in each case but the first.
func TestJobProfileOpenerChecksAgain(t *testing.T) {
	t.Parallel()

	r := newLocationRig(t)
	r.mustPut(t, locationOwner, firstConnection, "acme/infra", "")

	service, err := sharedProfileService(r.env.svc, r.env.cfg)
	if err != nil {
		t.Fatal(err)
	}

	r.port.profiles, r.port.log, r.port.gates = service, slog.New(slog.DiscardHandler), fixedGates(nil)

	started := func() *job.Job {
		var j job.Job

		j.ID, j.Spec.Unit = "job-1", r.unit
		j.Spec.Location, j.Spec.RefProtected = plannerLocation(firstConnection, "acme/infra", "main", ""), true

		return &j
	}
	opener := func() jobProfileOpener {
		return jobProfileOpener{jobProfiles: r.port, ref: fixedRef{protected: true, err: nil}}
	}

	for name, c := range map[string]struct {
		change func(o *jobProfileOpener, j *job.Job)
		want   error
		text   string
	}{
		"nothing changed": {func(*jobProfileOpener, *job.Job) {}, nil, ""},
		"the ref was not protected at the start": {
			func(_ *jobProfileOpener, j *job.Job) { j.Spec.RefProtected = false },
			job.ErrSecretsWithheld, "at the start",
		},
		"the ref is no longer protected": {
			func(o *jobProfileOpener, _ *job.Job) { o.ref = fixedRef{protected: false, err: nil} },
			job.ErrSecretsWithheld, "no longer",
		},
		"the filters fail": {
			func(o *jobProfileOpener, _ *job.Job) { o.ref = fixedRef{protected: true, err: errFilters} },
			errFilters, "",
		},
		"the server has no filters": {
			func(o *jobProfileOpener, _ *job.Job) { o.ref = nil }, job.ErrSecretsWithheld, "",
		},
		"the location is another one": {
			func(_ *jobProfileOpener, j *job.Job) { j.Spec.Location.Repository = "evil/infra" },
			job.ErrSecretsWithheld, "evil/infra",
		},
		"a gate is enforced": {
			func(o *jobProfileOpener, _ *job.Job) { o.gates = make(fixedGates, 1) }, job.ErrGateEnforced, "",
		},
		"the server has no profiles": {
			func(o *jobProfileOpener, _ *job.Job) { o.profiles = nil }, ErrMissingOption, "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			o, j := opener(), started()
			c.change(&o, j)

			_, err := o.OpenJobProfiles(t.Context(), nsChange(r.env.ns.CreatedAt, "acme", "open"), j, job.PhasePlan, "plan")
			if !errors.Is(err, c.want) || (err != nil && !strings.Contains(err.Error(), c.text)) {
				t.Errorf("open = %v, want %v with %q", err, c.want, c.text)
			}
		})
	}
}

// TestNewJobProfileOpener proves that the server gives the runner protocol an
// opener with each check, and a true nil when it keeps no profiles.
func TestNewJobProfileOpener(t *testing.T) {
	t.Parallel()

	r := newLocationRig(t)

	got, err := newJobProfileOpener(r.env.svc, r.env.cfg)
	if err != nil {
		t.Fatal(err)
	}

	o, ok := got.(jobProfileOpener)
	if !ok || o.profiles == nil || o.settings == nil || o.gates == nil || (r.env.cfg.sourceFilters != nil && o.ref == nil) {
		t.Errorf("opener = %+v, want one with each check", got)
	}

	r.env.cfg.profiles.store = nil

	if got, err = newJobProfileOpener(r.env.svc, r.env.cfg); err != nil || got != nil {
		t.Errorf("opener of a server with no profiles = %v, %v, want nil", got, err)
	}
}
