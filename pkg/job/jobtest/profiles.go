package jobtest

import (
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// profileCases returns the cases of the profiles that an open job reads.
func profileCases() []suiteCase {
	return []suiteCase{
		{"a job that did not end blocks the delete of each profile that it reads", testProfileInUse},
		{"the jobs of another namespace do not block the delete of a profile", testProfileOfOtherJobs},
		{"a damaged job blocks the delete of a profile until its cancel", testProfileOfDamagedJob},
		{"an escape in the stored job does not hide a profile", testProfileEscaped},
		{"a job in an end state does not block the delete of its profile", testProfileJobStates},
		{"too many large jobs to check refuse the delete", testProfileUnchecked},
		{"a job that only names a profile does not block its delete", testProfileOnlyNamed},
		{"a delete of a profile names at most the limit of jobs", testProfileManyJobs},
		{"a create refuses a deleted profile and stores nothing", testCreateDeletedProfile},
		{"a create refuses a profile of another namespace", testCreateForeignProfile},
		{"a delete of a profile and a create of its job never both win", testProfileDeleteRace},
	}
}

// deleteProfile deletes the profile with the ID and returns the error.
func deleteProfile(t *testing.T, h Harness, f fixture, id string) error {
	t.Helper()

	e := entry(f.unit, "profile:manage")
	e.Object = "namespace:" + f.fence.Namespace.String()

	return h.Domain.DeleteProfile(t.Context(), f.fence, id, e)
}

func testProfileInUse(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
	want := map[job.ID]identity.Object{j.ID: f.unit}

	// importedProfile is in no attachment: only the import of baseProfile reads it.
	for _, id := range []string{baseProfile, importedProfile, unitProfile} {
		err := deleteProfile(t, h, f, id)

		inUse, ok := errors.AsType[*profile.InUseError](err)
		if !ok || inUse.JobsCount != 1 || !maps.Equal(inUse.Jobs, want) {
			t.Fatalf("delete of %s = %v, want an InUseError with the job %s", id, err, j.ID)
		}
	}

	cancelJob(t, h, f, j.ID)
	assertState(t, h, j.ID, job.StateCanceled)

	for _, id := range []string{baseProfile, importedProfile, unitProfile} {
		if err := deleteProfile(t, h, f, id); err != nil {
			t.Fatalf("delete of %s after the end of the job = %v", id, err)
		}
	}
}

func testProfileOfOtherJobs(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	// The two namespaces have profiles with the same IDs.
	other, err := createNamespace(t, h, "beta")
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)

	if err := deleteProfile(t, h, fixture{fence: other, unit: unitIn(t, h, other)}, baseProfile); err != nil {
		t.Fatalf("delete of a profile that no job of its namespace reads = %v", err)
	}
}

func testProfileOfDamagedJob(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)

	if err := h.Domain.CutJobBody(t.Context(), j.ID); err != nil {
		t.Fatalf("CutJobBody = %v", err)
	}

	err := deleteProfile(t, h, f, baseProfile)

	inUse, ok := errors.AsType[*profile.InUseError](err)
	if !ok || !maps.Equal(inUse.Jobs, map[job.ID]identity.Object{j.ID: {}}) {
		t.Fatalf("delete = %v, want an InUseError with the job %s and no unit", err, j.ID)
	}

	entries := []audit.Entry{entry(f.unit, "job:cancel")}
	if _, err = h.Jobs.CancelDamaged(t.Context(), j.ID, f.fence, entries); err != nil {
		t.Fatalf("CancelDamaged = %v", err)
	}

	if err = deleteProfile(t, h, f, baseProfile); err != nil {
		t.Fatalf("delete after the cancel of the damaged job = %v", err)
	}
}

func testProfileEscaped(t *testing.T, h Harness) {
	t.Helper()

	setUp(t, h)

	// Each byte alone, because a letter, a digit and the hyphen have different escapes.
	for i := range len(baseProfile) {
		f := freshNamespace(t, h, "escape-"+strconv.Itoa(i))
		j := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
		escaped := fmt.Sprintf(`%s\u%04x%s`, baseProfile[:i], baseProfile[i], baseProfile[i+1:])

		if err := h.Domain.ReplaceInJobBody(t.Context(), j.ID, baseProfile, escaped); err != nil {
			t.Fatalf("ReplaceInJobBody = %v", err)
		}

		if err := deleteProfile(t, h, f, baseProfile); !errors.Is(err, profile.ErrInUse) {
			t.Errorf("delete of a profile that a job names as %s = %v, want ErrInUse", escaped, err)
		}
	}
}

// testProfileJobStates puts a job in each state of job.States, so that a store
// cannot miss a new state.
func testProfileJobStates(t *testing.T, h Harness) {
	t.Helper()

	setUp(t, h)

	for i, state := range job.States() {
		f := freshNamespace(t, h, "state-"+strconv.Itoa(i))
		create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)

		if err := h.Domain.SetJobStates(t.Context(), f.fence.Namespace, state); err != nil {
			t.Fatalf("SetJobStates(%s) = %v", state, err)
		}

		var want error
		if !state.Terminal() {
			want = profile.ErrInUse
		}

		if err := deleteProfile(t, h, f, baseProfile); !errors.Is(err, want) {
			t.Errorf("delete of a profile of a job in the state %s = %v, want %v", state, err, want)
		}
	}
}

// testProfileUnchecked makes the bodies of the jobs that name a profile larger
// than a delete reads. No job reads the profile, but the store cannot know it.
func testProfileUnchecked(t *testing.T, h Harness) {
	t.Helper()

	// The server accepts a body of this size, and reads fewer than five of them.
	const bodySize = 14 << 20

	if h.WriteState == nil {
		t.Skip("the store in memory holds no text of a job")
	}

	f := setUp(t, h)

	for range 5 {
		j := newJob(f.unit, job.OperationPlan, "")
		j.Spec.Profiles, j.Reason = nil, "see "+baseProfile
		stored := create(t, h, f, j, nil)

		large := baseProfile + strings.Repeat("x", bodySize)
		if err := h.Domain.ReplaceInJobBody(t.Context(), stored.ID, baseProfile, large); err != nil {
			t.Fatalf("ReplaceInJobBody = %v", err)
		}
	}

	var inUse *profile.InUseError
	if err := deleteProfile(t, h, f, baseProfile); !errors.As(err, &inUse) || !inUse.JobsUnchecked {
		t.Fatalf("delete = %v, want an InUseError for jobs that nobody checked", err)
	}
}

// testProfileOnlyNamed starts more jobs than a delete names. Each holds the ID of
// the profile in another field and reads no profile.
func testProfileOnlyNamed(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	unit := f.unit

	for i := range 101 {
		if i%job.MaxOpenPerUnit == 0 && i > 0 {
			var err error

			unit, err = h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", unitName(i))
			if err != nil {
				t.Fatalf("CreateUnit = %v", err)
			}
		}

		j := newJob(unit, job.OperationPlan, "")
		j.Spec.Profiles, j.Reason = nil, "see "+baseProfile
		create(t, h, fixture{fence: f.fence, unit: unit}, j, nil)
	}

	if err := deleteProfile(t, h, f, baseProfile); err != nil {
		t.Fatalf("delete of a profile that jobs name and do not read = %v", err)
	}
}

func testProfileManyJobs(t *testing.T, h Harness) {
	t.Helper()

	// More than the names.
	const jobs = 25

	f := setUp(t, h)
	unit := f.unit

	for i := range jobs {
		if i%job.MaxOpenPerUnit == 0 && i > 0 {
			var err error

			unit, err = h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", unitName(i))
			if err != nil {
				t.Fatalf("CreateUnit = %v", err)
			}
		}

		create(t, h, fixture{fence: f.fence, unit: unit}, newJob(unit, job.OperationPlan, ""), nil)
	}

	err := deleteProfile(t, h, f, baseProfile)

	inUse, ok := errors.AsType[*profile.InUseError](err)
	if !ok || inUse.JobsCount != jobs || inUse.JobsUnchecked || len(inUse.Jobs) != profile.MaxNamedJobs {
		t.Fatalf("delete = %v, want %d jobs and %d names", err, jobs, profile.MaxNamedJobs)
	}
}

func testCreateDeletedProfile(t *testing.T, h Harness) {
	t.Helper()

	for _, id := range []string{baseProfile, importedProfile, unitProfile} {
		if t.Failed() {
			return
		}

		f := freshNamespace(t, h, "acme-"+id)

		if err := deleteProfile(t, h, f, id); err != nil {
			t.Fatalf("delete of %s = %v", id, err)
		}

		wantNoCreate(t, h, f, newJob(f.unit, job.OperationPlan, ""))
	}
}

func testCreateForeignProfile(t *testing.T, h Harness) {
	t.Helper()

	setUp(t, h)

	// The namespace beta has no profile. The namespace acme has each ID.
	fence, err := h.Domain.CreateNamespace(t.Context(), "beta")
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	unit := unitIn(t, h, fence)
	wantNoCreate(t, h, fixture{fence: fence, unit: unit}, newJob(unit, job.OperationPlan, ""))
}

func testProfileDeleteRace(t *testing.T, h Harness) {
	t.Helper()

	const rounds = 8

	for i := range rounds {
		f := freshNamespace(t, h, "race-"+unitName(i))
		j := newJob(f.unit, job.OperationPlan, "")

		var (
			wg                  sync.WaitGroup
			start               = make(chan struct{})
			createErr, deletErr error
		)

		wg.Go(func() {
			<-start

			_, _, createErr = h.Jobs.Create(t.Context(), *j, nil, f.fence, nil)
		})

		wg.Go(func() {
			<-start

			deletErr = deleteProfile(t, h, f, baseProfile)
		})

		close(start)
		wg.Wait()

		created := createErr == nil && errors.Is(deletErr, profile.ErrInUse)
		deleted := deletErr == nil && errors.Is(createErr, profile.ErrNotFound)

		if !created && !deleted {
			t.Fatalf("create = %v and delete = %v, want exactly one of them", createErr, deletErr)
		}
	}
}

// freshNamespace creates the namespace name with the profiles of testPins and a
// unit.
func freshNamespace(t *testing.T, h Harness, name string) fixture {
	t.Helper()

	fence, err := createNamespace(t, h, namespace.Name(name))
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	return fixture{fence: fence, unit: unitIn(t, h, fence)}
}

// wantNoCreate checks that a create of j fails with profile.ErrNotFound and
// stores no job.
func wantNoCreate(t *testing.T, h Harness, f fixture, j *job.Job) {
	t.Helper()

	if _, _, err := h.Jobs.Create(t.Context(), *j, nil, f.fence, nil); !errors.Is(err, profile.ErrNotFound) {
		t.Fatalf("Create = %v, want profile.ErrNotFound", err)
	}

	if _, err := h.Jobs.Get(t.Context(), j.ID); !errors.Is(err, job.ErrNotFound) {
		t.Fatalf("Get of the refused job = %v, want ErrNotFound", err)
	}
}

// unitIn creates a unit in the namespace of fence.
func unitIn(t *testing.T, h Harness, fence namespace.Fence) identity.Object {
	t.Helper()

	unit, err := h.Domain.CreateUnit(t.Context(), fence, "opentofu", "network")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	return unit
}
