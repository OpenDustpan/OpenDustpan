package unitsettingssvc_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/execution"
	"opendustpan.org/opendustpan/internal/execution/executiontest"
	"opendustpan.org/opendustpan/internal/unitsettingssvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

var errStore = errors.New("store: connection to 10.0.0.5 refused")

// execOf returns the resolver over the settings and the profiles of r.
func (r *rig) execOf(t *testing.T) *unitsettingssvc.Execution {
	t.Helper()

	x, err := unitsettingssvc.NewExecution(r.store, r.profiles)
	if err != nil {
		t.Fatal(err)
	}

	return x
}

// selectProfile stores settings that select the profile id, with no check.
func (r *rig) selectProfile(id string) {
	s := settingsFor(r.unit)
	s.Execution = unitsettings.Execution{Source: job.SourceProfile, Profile: id}
	s.Version = 1
	r.store.records[r.unit.UnitID()] = s
}

func startOf(unit identity.Object, op job.Operation) *job.Spec {
	var s job.Spec

	s.Unit, s.Operation, s.Executor = unit, op, job.ExecutorRunner

	return &s
}

// refusalOf returns the refusal in err, and fails the test for another error.
func refusalOf(t *testing.T, err error) *job.ExecutionRefusedError {
	t.Helper()

	refused, ok := errors.AsType[*job.ExecutionRefusedError](err)
	if !ok {
		t.Fatalf("error = %v, want a refusal of the execution settings", err)
	}

	return refused
}

// TestSettingsDefault resolves a unit with no record and one with no source. Both get the
// default steps, with the default as the origin, and no profile is read.
func TestSettingsDefault(t *testing.T) {
	t.Parallel()

	for name, record := range map[string]bool{"no record": false, "no source": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, true)
			if record {
				r.store.records[r.unit.UnitID()] = settingsFor(r.unit)
			}

			// A start that names the code location and the pool keeps the default too.
			spec := startOf(r.unit, job.OperationPlan)
			spec.Location.Repository, spec.Location.Ref, spec.Pool = "acme/infra", "main", "pool-1"

			steps, evidence, err := r.execOf(t).Resolve(t.Context(), spec)
			if err != nil || steps != nil || evidence.StepsOrigin() != job.DefaultOrigin() ||
				evidence.TimeoutsOrigin() != job.DefaultOrigin() {
				t.Errorf("Resolve = %+v, %v, want the default", steps, err)
			}

			if len(r.profiles.reads) != 0 {
				t.Errorf("profiles read = %v, want none", r.profiles.reads)
			}
		})
	}
}

// profileOpener keeps the counter and the real service on the same signature.
type profileOpener interface {
	Open(ctx context.Context, a *profile.Actor, in profile.OpenInput) (profile.Opened, error)
}

var (
	_ profileOpener = (*profile.Service)(nil)
	_ profileOpener = (*countedProfiles)(nil)
)

// countedProfiles exposes both reads and opens so a resolver that starts
// using the full profile service cannot open a credential unnoticed.
type countedProfiles struct {
	*memRevisions

	opens int
}

func (p *countedProfiles) Open(context.Context, *profile.Actor, profile.OpenInput) (profile.Opened, error) {
	p.opens++
	return profile.Opened{}, errStore
}

// TestSettingsNoCredential resolves a plan command without a timeout. Only
// the command comes from the profile. The time limit keeps its default.
func TestSettingsNoCredential(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	doc, _, _ := strings.Cut(blockPlan, "  timeouts:")
	r.profiles.save(profileTwo, doc)
	r.selectProfile(profileTwo)
	profiles := &countedProfiles{memRevisions: r.profiles, opens: 0}
	x, err := unitsettingssvc.NewExecution(r.store, profiles)
	if err != nil {
		t.Fatal(err)
	}

	steps, evidence, err := x.Resolve(t.Context(), startOf(r.unit, job.OperationPlan))
	if err != nil || profiles.opens != 0 || !slices.Equal(profiles.reads, []string{profileTwo}) {
		t.Fatalf("Resolve = %v, reads = %v, opens = %d, want one read and no open", err, profiles.reads, profiles.opens)
	}

	o := evidence.StepsOrigin()
	if len(steps) != 1 || o.Source != job.SourceProfile || o.ProfileID != profileTwo || o.Revision != 1 ||
		evidence.TimeoutsOrigin() != job.DefaultOrigin() {
		t.Fatalf(
			"step origin = %+v, timeout origin = %+v, want the profile and the default",
			o,
			evidence.TimeoutsOrigin(),
		)
	}
}

// TestSettingsProfileSource resolves a unit that selects one of two profiles. The resolver
// reads that profile only, and each value has its own origin.
func TestSettingsProfileSource(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	r.profiles.save(profileTwo, blockPlan)
	r.selectProfile(profileOne)

	x := r.execOf(t)

	steps, evidence, err := x.Resolve(t.Context(), startOf(r.unit, job.OperationPlan))
	if err != nil {
		t.Fatal(err)
	}

	if len(steps) != 1 || steps[0].Name != "a" {
		t.Errorf("steps = %+v, want the step of the block", steps)
	}

	o := evidence.StepsOrigin()
	if o.Source != job.SourceProfile || o.ProfileID != profileOne || o.Revision != 1 ||
		!strings.HasPrefix(o.Digest, "sha256:") || evidence.TimeoutsOrigin() != o {
		t.Errorf("origins = %+v and %+v", o, evidence.TimeoutsOrigin())
	}

	if d := evidence.Timeout(job.PhasePlan); d != time.Hour {
		t.Errorf("time limit of the plan = %v, want 1h", d)
	}

	if slices.Contains(r.profiles.reads, profileTwo) {
		t.Errorf("profiles read = %v, want %s only", r.profiles.reads, profileOne)
	}
}

// TestSettingsOfAnOperationWithNoCommands resolves a refresh. The block names no command and
// no limit for it.
func TestSettingsOfAnOperationWithNoCommands(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	r.selectProfile(profileOne)

	steps, evidence, err := r.execOf(t).Resolve(t.Context(), startOf(r.unit, job.OperationRefresh))
	if err != nil || steps != nil || evidence.StepsOrigin() != job.DefaultOrigin() {
		t.Errorf("refresh = %+v, %v, want the default steps", steps, err)
	}
}

// TestSettingsUseTheNewestRevision saves a second revision. The next start uses it.
func TestSettingsUseTheNewestRevision(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	r.selectProfile(profileOne)
	r.profiles.save(profileOne, strings.Replace(blockPlan, "name: a", "name: b", 1))

	steps, evidence, err := r.execOf(t).Resolve(t.Context(), startOf(r.unit, job.OperationPlan))
	if err != nil || len(steps) != 1 || steps[0].Name != "b" || evidence.StepsOrigin().Revision != 2 {
		t.Errorf("Resolve = %+v, %v, want revision 2", steps, err)
	}
}

// refusedSource is a source that a start refuses.
type refusedSource struct {
	change  func(t *testing.T, r *rig)
	reason  string
	version string
	text    string
}

func refusedSources() map[string]refusedSource {
	image := "execution:\n  image: r.example/tofu@sha256:" + strings.Repeat("ab", 32) + "\n"

	return map[string]refusedSource{
		"unknown profile": {
			func(_ *testing.T, r *rig) { r.selectProfile(profileTwo) },
			job.ExecutionSourceMissing,
			"",
			profileTwo + " of",
		},
		"no block": {
			func(_ *testing.T, r *rig) { r.profiles.save(profileOne, "schemaVersion: 1\nvalues: { region: a }\n") },
			job.ExecutionSourceMissing, "2", "has no execution block",
		},
		"retracted newest revision": {
			func(t *testing.T, r *rig) { t.Helper(); r.profiles.retract(t, profileOne) },
			job.ExecutionSourceMissing,
			"1",
			"retracted",
		},
		"image": {
			func(_ *testing.T, r *rig) { r.profiles.save(profileOne, "schemaVersion: 1\n"+image) },
			job.ExecutionImageUnsupported, "2", "remove the image",
		},
		"damaged document": {
			func(_ *testing.T, r *rig) {
				r.profiles.save(profileOne, "schemaVersion: 1\nexecution: { pool: SECRET }\n")
			},
			job.ExecutionInvalid, "2", "not a valid document",
		},
		"stored steps": {
			func(_ *testing.T, r *rig) {
				s := r.store.records[r.unit.UnitID()]
				s.Steps = customSteps()
				r.store.records[r.unit.UnitID()] = s
			},
			job.ExecutionStoredSteps, "", r0Unit,
		},
		"unknown source": {
			func(_ *testing.T, r *rig) {
				s := r.store.records[r.unit.UnitID()]
				s.Execution.Source = "other"
				r.store.records[r.unit.UnitID()] = s
			},
			job.ExecutionSourceMissing, "", "not known",
		},
	}
}

// r0Unit is the name of the unit of the rig.
const r0Unit = "web/prod"

func customSteps() []job.Step {
	var s job.Step

	s.Name, s.Role, s.Phase, s.Args = "x", job.RoleTool, job.PhasePlan, []string{"tofu"}

	return []job.Step{s}
}

// TestSettingsMissing gives the resolver each source that it cannot use. It refuses, names
// the source, and never gives the default steps in its place.
func TestSettingsMissing(t *testing.T) {
	t.Parallel()

	for name, tc := range refusedSources() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, true)
			r.selectProfile(profileOne)
			tc.change(t, r)

			steps, _, err := r.execOf(t).Resolve(t.Context(), startOf(r.unit, job.OperationPlan))

			refused := refusalOf(t, err)
			if refused.Reason != tc.reason || refused.Version != tc.version ||
				!strings.Contains(refused.Detail, tc.text) || !errors.Is(err, job.ErrExecutionRefused) {
				t.Errorf("refusal = %+v, want %s at version %q with %q", refused, tc.reason, tc.version, tc.text)
			}

			if strings.Contains(refused.Detail, "SECRET") {
				t.Errorf("the refusal repeats the document: %q", refused.Detail)
			}

			if steps != nil {
				t.Errorf("a refusal gave steps: %+v", steps)
			}
		})
	}
}

// TestSettingsStoreFault makes each store fail. The answer is an error and no refusal, so a
// start does not write a denied entry for a store that does not answer.
func TestSettingsStoreFault(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	r.selectProfile(profileOne)
	r.profiles.err = errStore

	x := r.execOf(t)

	if _, _, err := x.Resolve(t.Context(), startOf(r.unit, job.OperationPlan)); !errors.Is(err, errStore) ||
		errors.Is(err, job.ErrExecutionRefused) {
		t.Errorf("Resolve = %v, want the error of the store", err)
	}

	if err := x.Usable(t.Context(), "acme", profileOne, 1); !errors.Is(err, errStore) ||
		errors.Is(err, job.ErrExecutionRefused) {
		t.Errorf("Usable = %v, want the error of the store", err)
	}
}

// TestNoProfiles resolves on a server that keeps no profiles.
func TestNoProfiles(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	r.selectProfile(profileOne)

	x, err := unitsettingssvc.NewExecution(r.store, nil)
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = x.Resolve(t.Context(), startOf(r.unit, job.OperationPlan))
	if got := refusalOf(t, err); got.Reason != job.ExecutionSourceMissing {
		t.Errorf("refusal = %+v", got)
	}

	if got := refusalOf(t, x.Usable(t.Context(), "acme", profileOne, 1)); got.Reason != job.ExecutionPlanRevision {
		t.Errorf("refusal of the revision = %+v", got)
	}

	if _, err := unitsettingssvc.NewExecution(nil, r.profiles); !errors.Is(err, unitsettingssvc.ErrMissingDependency) {
		t.Errorf("NewExecution with no settings = %v", err)
	}
}

// TestReadShowsTheBlock reads the source of a unit for a person: a refused image still has
// its block and its digest.
func TestReadShowsTheBlock(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	r.selectProfile(profileOne)
	r.profiles.save(profileOne, strings.Replace(blockPlan, "execution:\n",
		"execution:\n  image: r.example/tofu@sha256:"+strings.Repeat("ab", 32)+"\n", 1))

	got, err := r.execOf(t).Read(t.Context(), r.unit)

	if refused := refusalOf(t, err); refused.Reason != job.ExecutionImageUnsupported {
		t.Errorf("refusal = %+v, want the image", refused)
	}

	if _, ok := got.Block.Commands(job.OperationPlan); !ok || got.Revision != 2 || got.Digest == "" ||
		got.Block.Image() == "" {
		t.Errorf("Read = %+v", got)
	}
}

// TestLimitOfTheBlock saves a block above the limit under the resolver.
func TestLimitOfTheBlock(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	r.selectProfile(profileOne)
	r.profiles.save(profileOne, strings.Replace(blockPlan, "tofu, plan", strings.Repeat("a", execution.MaxBytes), 1))

	_, _, err := r.execOf(t).Resolve(t.Context(), startOf(r.unit, job.OperationPlan))
	if got := refusalOf(t, err); got.Reason != job.ExecutionLimit {
		t.Errorf("refusal = %+v", got)
	}
}

// writeCase is a write of the settings that needs an action.
type writeCase struct {
	before unitsettings.Execution
	after  unitsettings.Execution
	reset  bool
	needs  []identity.Action
}

func writeCases() map[string]writeCase {
	none := unitsettings.Execution{Source: "", Profile: ""}
	byDefault := unitsettings.Execution{Source: job.SourceDefault, Profile: ""}
	one := unitsettings.Execution{Source: job.SourceProfile, Profile: profileOne}
	two := unitsettings.Execution{Source: job.SourceProfile, Profile: profileTwo}
	manage, steps, read := identity.ActionUnitManage, identity.ActionUnitDefineSteps, identity.ActionProfileRead

	return map[string]writeCase{
		"select":        {none, one, false, []identity.Action{manage, steps, read}},
		"other profile": {two, one, false, []identity.Action{manage, steps, read}},
		"back":          {one, byDefault, false, []identity.Action{manage, steps}},
		"reset":         {one, none, true, []identity.Action{manage, steps}},
		"no change":     {one, one, false, []identity.Action{manage}},
		"default":       {none, byDefault, false, []identity.Action{manage}},
	}
}

func (r *rig) write(t *testing.T, tc writeCase) error {
	t.Helper()

	s := settingsFor(r.unit)
	s.Execution, s.Version = tc.before, 1
	r.store.records[r.unit.UnitID()] = s

	if tc.reset {
		return r.svc.Reset(t.Context(), byAda(), r.unit, 1)
	}

	next := settingsFor(r.unit)
	next.Execution = tc.after

	_, err := r.svc.Put(t.Context(), byAda(), &next, 1)

	return err
}

// TestSettingsSourceActions sends each write to the service, as if the route checked
// nothing. Without one of the actions, the service refuses, names it and writes nothing.
func TestSettingsSourceActions(t *testing.T) {
	t.Parallel()

	for name, tc := range writeCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, true)
			if err := r.write(t, tc); err != nil {
				t.Fatalf("write with each action = %v", err)
			}

			asked := make([]identity.Action, 0, len(r.authz.checks))
			for _, c := range r.authz.checks {
				asked = append(asked, identity.Action(strings.Fields(c)[1]))
			}

			if !slices.Equal(asked, tc.needs) {
				t.Errorf("checked = %v, want %v", asked, tc.needs)
			}

			for _, a := range tc.needs {
				tc.checkWithout(t, a)
			}
		})
	}
}

// checkWithout sends the write as a caller who lacks a.
func (tc writeCase) checkWithout(t *testing.T, a identity.Action) {
	t.Helper()

	r := newRig(t, true)
	r.authz.denied = map[identity.Action]bool{a: true}

	err := r.write(t, tc)

	denied, ok := errors.AsType[*unitsettingssvc.DeniedError](err)
	if !ok || denied.Action != a || !errors.Is(err, identity.ErrDenied) {
		t.Errorf("write without %s = %v, want a refusal that names it", a, err)
	}

	if len(r.store.entries) != 0 {
		t.Errorf("a write without %s wrote %d entries", a, len(r.store.entries))
	}
}

// TestAuthorizerFaultRefusesTheWrite makes the authorizer fail. The write stops, and the
// error is no refusal.
func TestAuthorizerFaultRefusesTheWrite(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	r.authz.err = errStore

	err := r.write(t, writeCases()["select"])
	if _, ok := errors.AsType[*unitsettingssvc.DeniedError](err); ok || !errors.Is(err, errStore) {
		t.Errorf("write = %v, want the error of the authorizer", err)
	}

	if len(r.store.entries) != 0 {
		t.Errorf("the write wrote %d entries", len(r.store.entries))
	}
}

// TestSourceCannotGoAwayInSilence sends settings with no source to a unit that has one, as
// a client that does not know the field does.
func TestSourceCannotGoAwayInSilence(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	tc := writeCases()["back"]
	tc.after.Source = ""

	if err := r.write(t, tc); !errors.Is(err, unitsettingssvc.ErrExecutionMissing) ||
		!errors.Is(err, unitsettings.ErrInvalid) {
		t.Errorf("write = %v, want ErrExecutionMissing", err)
	}
}

// TestUnknownProfileOfTheSource selects a profile that the namespace does not have.
func TestUnknownProfileOfTheSource(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	tc := writeCases()["select"]
	tc.after.Profile = profileTwo

	if err := r.write(t, tc); !errors.Is(err, unitsettingssvc.ErrProfileUnknown) {
		t.Errorf("write = %v, want ErrProfileUnknown", err)
	}

	r = newRig(t, true)
	r.profiles.err = errStore

	if err := r.write(t, writeCases()["select"]); !errors.Is(err, errStore) {
		t.Errorf("write with a store fault = %v, want its error", err)
	}
}

// TestExecutionPorts runs the conformance suite of the ports for the execution settings.
func TestExecutionPorts(t *testing.T) {
	t.Parallel()

	executiontest.RunExecutionPorts(t, func(t *testing.T) executiontest.ExecutionFixture {
		t.Helper()

		const deleted = "prf-0000000000000000000000000000000c"

		r := newRig(t, true)
		r.selectProfile(profileOne)
		r.profiles.retract(t, profileOne)
		r.profiles.save(profileOne, blockPlan)
		r.profiles.save(deleted, blockPlan)
		r.profiles.remove(deleted)

		bare, lost := r.unit.WithUnitID("unt-bare"), r.unit.WithUnitID("unt-lost")

		s := settingsFor(lost)
		s.Execution = unitsettings.Execution{Source: job.SourceProfile, Profile: profileTwo}
		r.store.records[lost.UnitID()] = s

		x := r.execOf(t)

		return executiontest.ExecutionFixture{
			Resolver: x, Check: x, Default: startOf(bare, job.OperationPlan),
			Selected: startOf(r.unit, job.OperationPlan), Missing: startOf(lost, job.OperationPlan),
			Namespace: "acme", Profile: profileOne, Live: 2, Retracted: 1, Deleted: deleted, Unknown: profileTwo,
			Fail: func(*testing.T) { r.profiles.err = errStore },
		}
	})
}

// TestStaleVersionIsAConflict writes and resets over an older version. The service refuses
// before it checks the actions, so the actions never come from another record.
func TestStaleVersionIsAConflict(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	r.selectProfile(profileOne)

	actor := byAda()
	in := settingsFor(r.unit)
	in.Execution = unitsettings.Execution{Source: job.SourceProfile, Profile: profileOne}

	if _, err := r.svc.Put(t.Context(), actor, &in, 0); !errors.Is(err, unitsettings.ErrConflict) {
		t.Errorf("Put = %v, want ErrConflict", err)
	}

	if err := r.svc.Reset(t.Context(), actor, r.unit, 0); !errors.Is(err, unitsettings.ErrConflict) {
		t.Errorf("Reset = %v, want ErrConflict", err)
	}

	if len(r.authz.checks) != 0 {
		t.Errorf("actions checked = %v, want none", r.authz.checks)
	}
}

func TestExecutionRevisionIdentity(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		id     profile.ID
		number int
	}{
		{"another profile", profileTwo, 1},
		{"no revision", profileOne, 0},
		{"negative revision", profileOne, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, true)
			revision := &r.profiles.documents[profileOne][0]
			revision.Profile, revision.Number = tc.id, tc.number

			if err := r.write(t, writeCases()["select"]); !errors.Is(err, unitsettingssvc.ErrProfileUnknown) {
				t.Errorf("write = %v, want ErrProfileUnknown", err)
			}
			if r.store.records[r.unit.UnitID()].Version != 1 {
				t.Error("the refused write changed the settings")
			}

			r.selectProfile(profileOne)
			x := r.execOf(t)
			steps, evidence, err := x.Resolve(t.Context(), startOf(r.unit, job.OperationPlan))
			if got := refusalOf(t, err); got.Reason != job.ExecutionSourceMissing || got.Version != "" ||
				len(steps) != 0 || evidence.StepsOrigin() != job.DefaultOrigin() {
				t.Error("the start used a revision that does not identify the selected profile")
			}
		})
	}
}

func TestUsableRequiresExactRevision(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		id     profile.ID
		number int
	}{
		{"another profile", profileTwo, 1},
		{"another revision", profileOne, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, true)
			revision := &r.profiles.documents[profileOne][0]
			revision.Profile, revision.Number = tc.id, tc.number
			err := r.execOf(t).Usable(t.Context(), "acme", profileOne, 1)
			if got := refusalOf(t, err); got.Reason != job.ExecutionPlanRevision {
				t.Errorf("phase refusal = %v", got)
			}
		})
	}
}

// TestUsable checks the revision of a job: only a live revision passes.
func TestUsable(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	r.profiles.save(profileOne, blockPlan)

	x := r.execOf(t)

	if err := x.Usable(t.Context(), "acme", profileOne, 1); err != nil {
		t.Errorf("live revision = %v, want nil", err)
	}

	// The number 0 reads the newest revision in the store. That one is live here, so only
	// the check of the number refuses it.
	if got := refusalOf(t, x.Usable(t.Context(), "acme", profileOne, 0)); got.Reason != job.ExecutionPlanRevision {
		t.Errorf("number zero with a live revision: refusal = %+v", got)
	}

	r.profiles.retract(t, profileOne)

	for name, tc := range map[string]struct {
		ns, id   string
		revision int
	}{
		"retracted":       {"acme", profileOne, 2},
		"unknown number":  {"acme", profileOne, 3},
		"number zero":     {"acme", profileOne, 0},
		"negative":        {"acme", profileOne, -1},
		"unknown profile": {"acme", profileTwo, 1},
		"other namespace": {"beta", profileOne, 1},
	} {
		err := x.Usable(t.Context(), namespace.Name(tc.ns), tc.id, tc.revision)
		if got := refusalOf(t, err); got.Reason != job.ExecutionPlanRevision {
			t.Errorf("%s: refusal = %+v", name, got)
		}
	}
}
