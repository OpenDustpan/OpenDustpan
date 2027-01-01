package job_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// svcProfiles is a profile port with scripted answers. A unit is covered when
// it has a pin or when a call fails.
type svcProfiles struct {
	mu     sync.Mutex
	asked  []string
	pins   []job.ProfilePin
	own    bool
	hasErr error
	ownErr error
	fixErr error
}

func (p *svcProfiles) HasProfiles(context.Context, identity.Object) (bool, error) {
	p.ask("has")

	return len(p.pins) > 0 || p.fixErr != nil || p.ownErr != nil, p.hasErr
}

func (p *svcProfiles) CheckLocation(_ context.Context, _ identity.Object, l job.Location) error {
	p.ask("own")

	if p.ownErr == nil && !p.own {
		return fmt.Errorf("%w: repository %q", job.ErrSecretsWithheld, l.Repository)
	}

	return p.ownErr
}

func (p *svcProfiles) FixProfiles(context.Context, identity.Object) ([]job.ProfilePin, error) {
	p.ask("fix")

	return p.pins, p.fixErr
}

func (p *svcProfiles) ask(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.asked = append(p.asked, name)
}

var errPort = errors.New("the port is gone")

// profileRig is a rig with one attached profile and the protected branch main.
func profileRig(t *testing.T) *rig {
	t.Helper()

	r := newRig(t, func(c *job.ServiceConfig, _ *rig) {
		c.RefProtected = &svcRefProtected{mu: sync.Mutex{}, branches: []string{"main"}, err: nil, calls: nil}
	})

	// Main asks the source filter only for a location with a connection, so a
	// profile job's planned location names one.
	inner := r.planner.spec
	r.planner.spec = func(u identity.Object, req *job.StartRequest) job.Spec {
		spec := inner(u, req)
		spec.Location.Connection = "gh-1"

		return spec
	}

	pin := goodPin(t)
	pin.Object = r.unit
	r.profiles.pins = []job.ProfilePin{pinOf(t, pin)}

	return r
}

func TestStartProfiles(t *testing.T) {
	t.Parallel()

	r := profileRig(t)

	j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.plan(""))
	if err != nil {
		t.Fatal(err)
	}

	stored, err := r.store.Get(t.Context(), j.ID)
	if err != nil || !reflect.DeepEqual(stored.Spec.Profiles, r.profiles.pins) {
		t.Errorf("pins of the job = %+v, %v, want the pins of the port", stored.Spec.Profiles, err)
	}

	if want := []string{"has", "own", "fix"}; !slices.Equal(r.profiles.asked, want) {
		t.Errorf("calls = %v, want %v", r.profiles.asked, want)
	}
}

// TestStartProfilesRefuses holds one row for each cause that stops the start of
// a job of a unit with a profile.
func TestStartProfilesRefuses(t *testing.T) {
	t.Parallel()

	foreign := goodPin(t)
	foreign.Object = foreign.Object.WithUnitID("ws-foreign")
	foreignPin := pinOf(t, foreign)

	at := func(repo, ref, revision string) job.Location {
		return job.Location{Connection: "gh-1", Repository: repo, Ref: ref, Directory: "", Revision: revision}
	}

	for name, row := range map[string]struct {
		change func(r *rig, req *job.StartRequest)
		want   error
		text   string
	}{
		"a missing connection": {func(r *rig, _ *job.StartRequest) {
			loc := at("acme/infra", "main", "")
			loc.Connection = ""
			r.planAt(loc)
		}, job.ErrSecretsWithheld, "no connection"},
		"a feature branch": {func(r *rig, _ *job.StartRequest) {
			r.planAt(at("acme/infra", "feature", ""))
		}, job.ErrSecretsWithheld, `"feature"`},
		"a commit in the plan": {func(r *rig, _ *job.StartRequest) {
			r.planAt(at("acme/infra", "main", "abcdef0"))
		}, job.ErrSecretsWithheld, "commit"},
		"a commit that the planner drops": {func(_ *rig, req *job.StartRequest) {
			req.Location = at("acme/infra", "main", "abcdef0")
		}, job.ErrSecretsWithheld, "commit"},
		"another repository": {func(r *rig, _ *job.StartRequest) {
			r.profiles.own = false
		}, job.ErrSecretsWithheld, `"acme/infra"`},
		"no attachments":   {func(r *rig, _ *job.StartRequest) { r.profiles.hasErr = errPort }, errPort, ""},
		"no settings":      {func(r *rig, _ *job.StartRequest) { r.profiles.ownErr = errPort }, errPort, ""},
		"a failed profile": {func(r *rig, _ *job.StartRequest) { r.profiles.fixErr = errPort }, errPort, ""},
		"the pin of another unit": {func(r *rig, _ *job.StartRequest) {
			r.profiles.pins = []job.ProfilePin{foreignPin}
		}, job.ErrInvalid, "another unit"},
		"a pin with no constructor": {func(r *rig, _ *job.StartRequest) {
			r.profiles.pins = make([]job.ProfilePin, 1)
		}, job.ErrInvalid, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := profileRig(t)
			req := r.plan("")
			row.change(r, &req)

			_, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
			if !errors.Is(err, row.want) || !strings.Contains(err.Error(), row.text) {
				t.Errorf("StartOnce = %v, want %v with %q", err, row.want, row.text)
			}

			// The handler writes the audit entry on the action that this names.
			if refused, ok := errors.AsType[*job.StartRefusalError](err); !ok ||
				refused.Action != identity.ActionUnitRunPlan {
				t.Errorf("refusal = %+v, want the start action", refused)
			}

			if n := len(r.store.creates); n != 0 {
				t.Errorf("jobs = %d, want none", n)
			}
		})
	}
}

// planAt makes the planner answer the location l.
func (r *rig) planAt(l job.Location) {
	first := r.planner.spec
	r.planner.spec = func(u identity.Object, req *job.StartRequest) job.Spec {
		spec := first(u, req)
		spec.Location = l

		return spec
	}
}
