package job_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
)

func testFiles() *job.FileSet {
	return &job.FileSet{
		Digest: "sha256:" + strings.Repeat("a", 64), ManifestSize: 60, TarSize: 1024,
		Limits: job.FileSetLimits{Manifest: 100, Tar: 2048, Content: 800, File: 500, Entries: 5},
	}
}

func TestStartAssignmentVersion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files *job.FileSet
		names []string
	}{
		{"files", testFiles(), nil},
		{"variables", nil, []string{"region"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			plan := r.planner.spec
			r.planner.spec = func(u identity.Object, req *job.StartRequest) job.Spec {
				s := plan(u, req)
				s.Location = emptyLocation()
				s.LocationSource = ""
				spec, err := s.WithRunInputs(tc.files, tc.names)
				if err != nil {
					t.Fatal(err)
				}
				return spec
			}
			if _, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.plan("client-key")); err != nil {
				t.Fatal(err)
			}
			if got := r.store.creates[0].dispatch.Version; got != runner.FileSetAssignmentVersion {
				t.Fatalf("version = %d", got)
			}
		})
	}
}

func TestAssignmentInputGuards(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	req := r.plan("")
	spec := r.planner.spec(r.unit, &req)
	if _, err := spec.WithRunInputs(testFiles(), nil); !errors.Is(err, job.ErrInvalid) {
		t.Fatal("accepted location and files")
	}
	spec.Location = emptyLocation()
	filesOnly, err := spec.WithRunInputs(testFiles(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := filesOnly.AssignmentVersion(job.PhaseApply); !errors.Is(err, job.ErrInvalid) {
		t.Fatal("accepted a file set without variables for an apply phase")
	}
	names := []string{"region"}
	inputs, err := spec.WithRunInputs(testFiles(), names)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		phase  job.PhaseKind
		change func(*job.Spec)
	}{
		{"apply", job.PhaseApply, func(*job.Spec) {}},
		{"location", job.PhasePlan, func(s *job.Spec) { s.Location.Repository = "repo" }},
		{"write back", job.PhasePlan, func(s *job.Spec) { s.Executor = job.ExecutorWriteBack }},
		{"wrong command", job.PhasePlan, func(s *job.Spec) { s.Steps[0].Args = []string{"tofu", "show", "plan"} }},
		{"no steps", job.PhasePlan, func(s *job.Spec) { s.Steps = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := inputs
			s.Steps = append([]job.Step(nil), inputs.Steps...)
			tc.change(&s)
			if _, err := s.AssignmentVersion(tc.phase); !errors.Is(err, job.ErrInvalid) {
				t.Fatal("accepted invalid inputs")
			}
		})
	}
}

func TestAssignmentWithProfiles(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	req := r.plan("")
	spec := r.planner.spec(r.unit, &req)
	spec = spec.WithExecution(job.Execution{})
	spec.Profiles = []job.ProfilePin{pinOf(t, goodPin(t))}
	if got, err := spec.AssignmentVersion(job.PhasePlan); err != nil || got != 3 {
		t.Fatalf("profile version = %d, %v, want 3", got, err)
	}

	spec.Location = emptyLocation()
	spec.LocationSource = ""
	both, err := spec.WithRunInputs(testFiles(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := both.AssignmentVersion(job.PhasePlan); err != nil || got != 4 {
		t.Fatalf("profile and file set version = %d, %v, want 4", got, err)
	}
}

func TestQueuedAssignmentVersions(t *testing.T) {
	t.Parallel()

	for required, allowed := range map[int][]int{
		1: {1, 2, 3},
		2: {2, 3},
		3: {3},
		4: {4},
	} {
		for stored := range 6 {
			if got := job.AssignmentMatches(stored, required); got != slices.Contains(allowed, stored) {
				t.Errorf("stored %d, required %d: match = %t", stored, required, got)
			}
		}
	}
}
