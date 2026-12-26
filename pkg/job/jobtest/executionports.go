package jobtest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ExecutionFixture is the fixture of RunExecutionPorts: both ports of the execution
// settings over one store, with a unit and its profile.
type ExecutionFixture struct {
	Resolver job.ExecutionResolver
	Check    job.RevisionCheck
	// Default is a start of a unit that selects no source.
	Default *job.Spec
	// Selected is a start of a unit that selects Profile. Its block has commands for the
	// operation of the start.
	Selected *job.Spec
	// Missing is a start of a unit that selects a profile that does not exist.
	Missing *job.Spec
	// Namespace holds Profile.
	Namespace namespace.Name
	// Profile is the ID of a profile whose revision Live can be used and whose revision
	// Retracted is retracted. Live is the newest revision.
	Profile         string
	Live, Retracted int
	// Deleted is the ID of a deleted profile, whose revision 1 was live.
	Deleted string
	// Unknown is the ID of no profile.
	Unknown string
	// Fail makes each later read of a profile fail with an error of the store.
	Fail func(t *testing.T)
}

// RunExecutionPorts runs the conformance suite of job.ExecutionResolver and
// job.RevisionCheck. newFixture returns a new store for each case.
func RunExecutionPorts(t *testing.T, newFixture func(t *testing.T) ExecutionFixture) {
	t.Helper()

	for _, tc := range []struct {
		name string
		run  func(t *testing.T, f *ExecutionFixture)
	}{
		{"a unit with no source keeps the default", testResolveDefault},
		{"a profile gives its steps and its revision", testResolveProfile},
		{"a missing profile is a refusal with no steps", testResolveMissing},
		{"a live revision can be used", testUsableLive},
		{"a revision that is gone is a refusal", testUsableGone},
		{"a store that does not answer is no refusal", testExecutionFault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			tc.run(t, &f)
		})
	}
}

func testResolveDefault(t *testing.T, f *ExecutionFixture) {
	t.Helper()

	got, err := f.Resolver.Resolve(t.Context(), f.Default)
	if err != nil || got.Steps != nil || got.Execution.StepsOrigin() != job.DefaultOrigin() ||
		got.Execution.TimeoutsOrigin() != job.DefaultOrigin() {
		t.Fatalf("Resolve = %+v, %v; want no steps and the default origin", got, err)
	}
}

func testResolveProfile(t *testing.T, f *ExecutionFixture) {
	t.Helper()

	got, err := f.Resolver.Resolve(t.Context(), f.Selected)
	if err != nil {
		t.Fatalf("Resolve = %v", err)
	}

	o := got.Execution.StepsOrigin()
	if o.Source != job.SourceProfile || o.ProfileID != f.Profile || o.Revision != f.Live {
		t.Fatalf("origin of the steps = %+v, want revision %d of %s", o, f.Live, f.Profile)
	}

	if err := job.ValidateSteps(got.Steps); err != nil || len(got.Steps) == 0 {
		t.Fatalf("steps = %+v, %v; want valid steps", got.Steps, err)
	}
}

func testResolveMissing(t *testing.T, f *ExecutionFixture) {
	t.Helper()

	got, err := f.Resolver.Resolve(t.Context(), f.Missing)

	refused, ok := errors.AsType[*job.ExecutionRefusedError](err)
	if !ok || !errors.Is(err, job.ErrExecutionRefused) || refused.Reason != job.ExecutionSourceMissing ||
		refused.Source != job.SourceProfile {
		t.Fatalf("Resolve = %v, want the refusal of a missing profile", err)
	}

	if got.Steps != nil {
		t.Fatalf("a refusal gave the steps %+v", got.Steps)
	}
}

func testUsableLive(t *testing.T, f *ExecutionFixture) {
	t.Helper()

	if err := f.Check.Usable(t.Context(), f.Namespace, f.Profile, f.Live); err != nil {
		t.Fatalf("Usable = %v, want nil", err)
	}
}

func testUsableGone(t *testing.T, f *ExecutionFixture) {
	t.Helper()

	for _, tc := range []struct {
		name     string
		ns       namespace.Name
		id       string
		revision int
	}{
		{"a retracted revision", f.Namespace, f.Profile, f.Retracted},
		{"an unknown revision", f.Namespace, f.Profile, f.Live + 1},
		{"the number that names the newest revision", f.Namespace, f.Profile, 0},
		{"a deleted profile", f.Namespace, f.Deleted, 1},
		{"an unknown profile", f.Namespace, f.Unknown, 1},
		{"a profile of another namespace", f.Namespace + "-other", f.Profile, f.Live},
	} {
		err := f.Check.Usable(t.Context(), tc.ns, tc.id, tc.revision)

		refused, ok := errors.AsType[*job.ExecutionRefusedError](err)
		if !ok || refused.Reason != job.ExecutionPlanRevision {
			t.Errorf("%s: Usable = %v, want the refusal of the revision", tc.name, err)
		}
	}
}

func testExecutionFault(t *testing.T, f *ExecutionFixture) {
	t.Helper()

	f.Fail(t)

	if err := f.Check.Usable(t.Context(), f.Namespace, f.Profile, f.Live); err == nil ||
		errors.Is(err, job.ErrExecutionRefused) {
		t.Errorf("Usable = %v, want an error that is no refusal", err)
	}

	got, err := f.Resolver.Resolve(t.Context(), f.Selected)
	if err == nil || errors.Is(err, job.ErrExecutionRefused) || got.Steps != nil {
		t.Errorf("Resolve = %+v, %v; want an error that is no refusal and no steps", got, err)
	}
}
