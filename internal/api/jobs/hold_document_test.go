package jobs_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

type heldJobs struct {
	*fakeJobs

	hold  changehold.JobHold
	reads int
}

func (s *heldJobs) JobChangeHold(_ context.Context, unitID, jobID string) (changehold.JobHold, error) {
	s.reads++
	if unitID != testUnit || jobID != testJob {
		return changehold.JobHold{}, changehold.ErrInvalid
	}

	return s.hold, nil
}

func newHeldJobs(t *testing.T, state job.State, code changehold.OpenCode) *heldJobs {
	t.Helper()

	j := runningJob(t, testJob)
	j.Spec.Steps[0].ChangesResources = true
	j.Spec.Steps[0].Phase = job.PhaseApply
	j.State = state

	return &heldJobs{
		fakeJobs: newFakeJobs(j),
		hold:     changehold.JobHold{OpenedAt: time.Unix(1, 0).UTC(), Reason: code, AcceptedOutcome: ""},
		reads:    0,
	}
}

func TestJobDocumentReportsOpenHold(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		state    job.State
		code     changehold.OpenCode
		accepted string
		outcome  string
	}{
		{job.StateFailed, changehold.OpenLeaseEnded, "", "unknown"},
		{job.StateFailed, changehold.OpenReconciled, "", "unknown"},
		{job.StateFailed, changehold.OpenGivenBack, "", "unknown"},
		{job.StateCanceled, changehold.OpenCanceled, "", "unknown"},
		{job.StateSucceeded, changehold.OpenLeaseLost, "succeeded", "succeeded"},
		{job.StateFailed, changehold.OpenLeaseLost, "failed", "failed"},
		{job.StateSucceeded, changehold.OpenStepNotEnded, "succeeded", "succeeded"},
		{job.StateFailed, changehold.OpenStepNotEnded, "failed", "failed"},
		// The restore can synthesize a failed job or combine the job in the
		// backup with a newer signed result from the live installation.
		{job.StateFailed, changehold.OpenRestored, "", "unknown"},
		{job.StateFailed, changehold.OpenLeaseLost, "", "unknown"},
		{job.StateFailed, changehold.OpenLeaseLost, "succeeded", "succeeded"},
		{job.StateSucceeded, changehold.OpenRestored, "failed", "failed"},
		{job.StateFailed, changehold.OpenRestored, "failed", "failed"},
	} {
		store := newHeldJobs(t, tc.state, tc.code)
		store.hold.AcceptedOutcome = tc.accepted
		handler := newHandler(t, newAuthorizer(holdsBoth()...), store)
		rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})
		if rec.Code != http.StatusOK || store.reads != 1 {
			t.Fatalf("GET = %d, reads = %d", rec.Code, store.reads)
		}

		var doc struct {
			State       string            `json:"state"`
			Outcome     string            `json:"outcome"`
			OutcomeCode string            `json:"outcomeCode"`
			Hold        map[string]string `json:"changeHold"`
		}

		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}

		if doc.State != string(tc.state) || doc.Outcome != tc.outcome || doc.OutcomeCode != "end-not-confirmed" ||
			len(
				doc.Hold,
			) != 2 || doc.Hold["reason"] != string(tc.code) || doc.Hold["openedAt"] != "1970-01-01T00:00:01Z" {
			t.Errorf("%+v: got %+v", tc, doc)
		}
	}
}

func TestJobDocumentProtectsTheHold(t *testing.T) {
	t.Parallel()

	const unsafe = "person-secret"
	store := newHeldJobs(t, job.StateFailed, unsafe)
	denied := newHandler(t, newAuthorizer(string(identity.ActionNamespaceRead)+" acme"), store)
	req := request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken}
	if rec := serve(t, denied, req); rec.Code != http.StatusNotFound || store.reads != 0 {
		t.Fatalf("unreadable GET = %d, reads = %d", rec.Code, store.reads)
	}

	allowed := newHandler(t, newAuthorizer(holdsBoth()...), store)
	rec := serve(t, allowed, req)
	if rec.Code != http.StatusInternalServerError ||
		strings.Contains(rec.Body.String(), unsafe) {
		t.Fatalf("damaged opening = %d %s", rec.Code, rec.Body.String())
	}

	store.hold.Reason = changehold.OpenRestored
	store.hold.AcceptedOutcome = unsafe
	rec = serve(t, allowed, req)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), unsafe) {
		t.Fatalf("damaged outcome = %d %s", rec.Code, rec.Body.String())
	}

	store.hold = changehold.JobHold{OpenedAt: time.Time{}, Reason: "", AcceptedOutcome: ""}
	rec = serve(t, allowed, req)
	if rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"changeHold":null`) {
		t.Fatalf("absent opening = %d %s", rec.Code, rec.Body.String())
	}
}
