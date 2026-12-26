package dustpan_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/stack"
)

// forgedJobBody names another job ID and another start time in the usual
// spellings of a body key. The job ID of an update comes only from the job
// token that starts it. The start time comes only from the clock of the database.
const forgedJobBody = `{"jobID":"job-2","jobId":"job-2","job_id":"job-2",` +
	`"startTime":123,"startedAt":"2001-01-01T00:00:00Z","started_at":"2001-01-01T00:00:00Z"}`

func TestPulumiUpdateIdentity(t *testing.T) {
	t.Parallel()

	for _, want := range []stack.UpdateStatus{stack.StatusSucceeded, stack.StatusFailed} {
		t.Run(string(want), func(t *testing.T) {
			t.Parallel()
			checkUpdateIdentity(t, want)
		})
	}
}

func checkUpdateIdentity(t *testing.T, want stack.UpdateStatus) {
	t.Helper()

	clock := &refusalClock{mu: sync.Mutex{}, now: time.Date(2026, time.October, 8, 21, 0, 0, 0, time.UTC)}
	e := setupJobGate(t, func(*sqlite.Store) (time.Time, []dustpan.Option) {
		return clock.Now(), []dustpan.Option{dustpan.WithClock(clock.Now)}
	})
	run := updateRun{f: e.f, want: want}
	e.bindJobToStack(t)
	e.setApplyPhase(t, "job-1")

	jobUpdate := run.complete(t, updateCalls{name: "job update", create: e.token, start: e.token, body: forgedJobBody})
	if jobUpdate.JobID != "job-1" || string(jobUpdate.ID) == jobUpdate.JobID {
		t.Fatalf("job update %q has job ID %q, want a distinct job ID job-1", jobUpdate.ID, jobUpdate.JobID)
	}

	seen := map[stack.UpdateID]bool{jobUpdate.ID: true}

	for _, tc := range []updateCalls{
		{name: "CLI update", create: adminToken, start: adminToken, body: "{}"},
		{name: "CLI update with a forged job ID", create: adminToken, start: adminToken, body: forgedJobBody},
		{name: "job creates and the CLI starts", create: e.token, start: adminToken, body: "{}"},
	} {
		cli := run.complete(t, tc)
		if cli.JobID != "" || seen[cli.ID] || string(cli.ID) == jobUpdate.JobID {
			t.Fatalf("%s: update %q has job ID %q, want a new update and no job ID", tc.name, cli.ID, cli.JobID)
		}

		seen[cli.ID] = true
	}
}

// updateCalls names one update and the credential of each of its calls.
type updateCalls struct {
	name, create, start, body string
}

type updateRun struct {
	f    fixture
	want stack.UpdateStatus
}

func (r updateRun) complete(t *testing.T, calls updateCalls) stack.Update {
	t.Helper()
	t.Logf("update run: %s", calls.name)

	const path = "/api/stacks/acme/web/prod/update"

	var created struct {
		ID stack.UpdateID `json:"updateID"`
	}

	status, body := r.f.do(t, http.MethodPost, path, calls.create, calls.body)
	if status != http.StatusOK || json.Unmarshal([]byte(body), &created) != nil || created.ID == "" {
		t.Fatalf("create update returned %d, want 200 and an update ID", status)
	}

	target := path + "/" + string(created.ID)

	var started gateUpdateStarted

	before := r.databaseNow(t)

	status, body = r.f.do(t, http.MethodPost, target, calls.start, calls.body)
	if status != http.StatusOK || json.Unmarshal([]byte(body), &started) != nil || started.Token == "" {
		t.Fatalf("start update returned %d, want 200 and a lease", status)
	}

	between := r.databaseNow(t)

	const completion = `{"status":%q,"jobID":"job-2","jobId":"job-2","job_id":"job-2",` +
		`"endTime":123,"endedAt":"2001-01-01T00:00:00Z","ended_at":"2001-01-01T00:00:00Z"}`

	req := authRequest{
		method: http.MethodPost, path: target + "/complete",
		auth: "update-token " + started.Token,
		body: fmt.Sprintf(completion, r.want),
	}
	if status, _ = doWithAuth(t, r.f, req); status != http.StatusOK {
		t.Fatalf("complete update returned %d, want 200", status)
	}

	first, after := r.readBack(t, created.ID), r.databaseNow(t)
	checkBetween(t, "start", first.StartedAt, before, between)
	checkBetween(t, "end", first.EndedAt, between, after)

	return r.retry(t, req, first, after)
}

// checkBetween fails the test when at, the time of the name part of an update, is
// not from lo to hi.
func checkBetween(t *testing.T, name string, at, lo, hi time.Time) {
	t.Helper()

	if at.Before(lo) || at.After(hi) {
		t.Fatalf("%s of the update = %v, want a time from %v to %v", name, at, lo, hi)
	}
}

// retry sends the completion req again after the clock of the database passed
// after. The update must keep the times of first.
func (r updateRun) retry(t *testing.T, req authRequest, first stack.Update, after time.Time) stack.Update {
	t.Helper()

	for now := after; !now.After(after); {
		now = r.databaseNow(t)
	}

	if status, _ := doWithAuth(t, r.f, req); status != http.StatusOK {
		t.Fatalf("retry completion returned %d, want 200", status)
	}

	got := r.readBack(t, first.ID)
	if !got.StartedAt.Equal(first.StartedAt) || !got.EndedAt.Equal(first.EndedAt) {
		t.Fatalf("update %q ran from %v to %v after a retry, want %v to %v",
			got.ID, got.StartedAt, got.EndedAt, first.StartedAt, first.EndedAt)
	}

	return got
}

// databaseNow returns the time of the clock of the database.
func (r updateRun) databaseNow(t *testing.T) time.Time {
	t.Helper()

	now, err := r.f.store.DatabaseNow(t.Context())
	if err != nil {
		t.Fatalf("read the clock of the database: %v", err)
	}

	return now
}

func (r updateRun) readBack(t *testing.T, id stack.UpdateID) stack.Update {
	t.Helper()

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatalf("stack reference: %v", err)
	}

	got, err := r.f.store.GetUpdate(t.Context(), ref, id)
	if err != nil {
		t.Fatalf("get update: %v", err)
	}

	if got.ID != id || got.Status != r.want {
		t.Fatalf("got update %q with status %q, want %q %q", got.ID, got.Status, id, r.want)
	}

	return got
}
