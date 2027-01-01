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

var errRead = errors.New("the read failed")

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

	rows := map[job.ID]jobstore.Row{
		"job-reads":   row(1, "job-reads", encode(t, &reader)),
		"job-names":   row(2, "job-names", encode(t, &other)),
		"job-damaged": row(3, "job-damaged", "{ "+root),
	}

	got, err := jobstore.ProfileUsers(profile.ID(root), []jobstore.OpenJob{
		{ID: "job-reads", Bytes: 1}, {ID: "job-names", Bytes: 1}, {ID: "job-damaged", Bytes: 1},
	}, func(id job.ID) (jobstore.Row, error) { return rows[id], nil })
	if err != nil {
		t.Fatalf("ProfileUsers = %v", err)
	}

	want := map[job.ID]identity.Object{"job-reads": reader.Spec.Unit, "job-damaged": noUnit()}
	if got.Count != len(want) || got.Unchecked || !maps.Equal(got.Jobs, want) {
		t.Errorf("ProfileUsers = %+v, want %+v", got, want)
	}

	// The read stops before the bodies are too large, and it says so.
	reads := 0

	got, err = jobstore.ProfileUsers(profile.ID(root), []jobstore.OpenJob{
		{ID: "job-names", Bytes: 64 << 20}, {ID: "job-names", Bytes: 1},
	}, func(id job.ID) (jobstore.Row, error) {
		reads++

		return rows[id], nil
	})
	if err != nil || got.Count != 0 || !got.Unchecked || !got.Any() || reads != 1 {
		t.Errorf("ProfileUsers over the limit = %+v, %v after %d reads, want unchecked after 1", got, err, reads)
	}
}

func TestProfileUsersStopsAtNamespaceLimit(t *testing.T) {
	t.Parallel()

	var damaged jobstore.Row

	reads := 0
	got, err := jobstore.ProfileUsers("prf-1", make([]jobstore.OpenJob, job.MaxOpenPerNamespace+1),
		func(job.ID) (jobstore.Row, error) {
			reads++
			return damaged, nil
		})
	if err != nil || reads != job.MaxOpenPerNamespace || !got.Unchecked || got.Count != reads {
		t.Fatalf("readers = %+v, %v after %d reads, limit %d", got, err, reads, job.MaxOpenPerNamespace)
	}
}

func TestProfileUsersFailsOnAFailedRead(t *testing.T) {
	t.Parallel()

	_, err := jobstore.ProfileUsers("prf-1", []jobstore.OpenJob{{ID: "job-1", Bytes: 1}},
		func(job.ID) (jobstore.Row, error) { return jobstore.Row{}, errRead })
	if !errors.Is(err, errRead) {
		t.Fatalf("ProfileUsers = %v, want the error of the read", err)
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
