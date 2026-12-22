package jobstore_test

import (
	"errors"
	"maps"
	"testing"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
)

var errPage = errors.New("the page failed")

// TestProfileUsers reads rows that a store selected by the text of the ID. The
// text alone does not make a job a reader of the profile, and a row that does
// not decode counts as one.
func TestProfileUsers(t *testing.T) {
	t.Parallel()

	reader := fullJob(t)
	root := reader.Spec.Profiles[0].Params().Root.ID

	other := fullJob(t)
	other.Spec.Profiles = nil
	other.Reason = "waits for " + root

	row := func(seq int64, id job.ID, body string) jobstore.Row {
		return jobstore.Row{
			ID: id, Namespace: reader.Spec.Unit.Namespace(), NamespaceID: "", UnitID: reader.Spec.Unit.UnitID(),
			Seq: seq, State: job.StateQueued, Wait: "", Phase: 0, Changes: false, Operation: "", Key: "",
			Version: 1, Body: body, CreatedMs: 1, UpdatedMs: 1, StateChangedMs: 1,
		}
	}

	rows := []jobstore.Row{
		row(1, "job-reads", encode(t, &reader)),
		row(2, "job-names", encode(t, &other)),
		row(3, "job-damaged", "{ "+root),
	}

	jobs, count, err := jobstore.ProfileUsers(profile.ID(root), func(after int64, _ int32) ([]jobstore.Row, error) {
		if after != 0 {
			t.Errorf("a short page is the last one, but the read asks for the rows after %d", after)
		}

		return rows, nil
	})
	if err != nil {
		t.Fatalf("ProfileUsers = %v", err)
	}

	want := map[job.ID]identity.Object{"job-reads": reader.Spec.Unit, "job-damaged": noUnit()}
	if count != len(want) || !maps.Equal(jobs, want) {
		t.Errorf("ProfileUsers = %d %+v, want %+v", count, jobs, want)
	}
}

// TestProfileUsersStops reads pages that never end. The read must stop, and the
// rows that it did not read count as one job.
func TestProfileUsersStops(t *testing.T) {
	t.Parallel()

	other := fullJob(t)
	other.Spec.Profiles = nil
	body, rows := encode(t, &other), 0

	jobs, count, err := jobstore.ProfileUsers("prf-1", func(after int64, limit int32) ([]jobstore.Row, error) {
		page := make([]jobstore.Row, 0, limit)
		for i := range int64(limit) {
			page = append(page, jobstore.Row{
				ID: job.ID("job-1"), Namespace: other.Spec.Unit.Namespace(), NamespaceID: "",
				UnitID: other.Spec.Unit.UnitID(), Seq: after + i + 1, State: job.StateQueued, Wait: "", Phase: 0,
				Changes: false, Operation: "", Key: "", Version: 1, Body: body, CreatedMs: 1, UpdatedMs: 1,
				StateChangedMs: 1,
			})
		}

		rows += len(page)

		return page, nil
	})
	if err != nil || count != 1 || len(jobs) != 0 || rows != 100 {
		t.Errorf(
			"ProfileUsers = %d %v, %v after %d rows, want 1 job with no name after 100 rows",
			count,
			jobs,
			err,
			rows,
		)
	}
}

func TestProfileUsersFailsOnAFailedPage(t *testing.T) {
	t.Parallel()

	_, _, err := jobstore.ProfileUsers("prf-1", func(int64, int32) ([]jobstore.Row, error) { return nil, errPage })
	if !errors.Is(err, errPage) {
		t.Fatalf("ProfileUsers = %v, want the error of the page", err)
	}
}

func encode(t *testing.T, j *job.Job) string {
	t.Helper()

	body, err := jobstore.EncodeJobBody(j)
	if err != nil {
		t.Fatalf("EncodeJobBody = %v", err)
	}

	return body
}

func noUnit() identity.Object { return identity.Object{} }
