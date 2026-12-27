package dustpan

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
)

// reviewAnswer is the part of a job answer that these tests read.
type reviewAnswer struct {
	State    string      `json:"state"`
	Reason   string      `json:"reason"`
	Delivery reviewMerge `json:"delivery"`
}

type reviewMerge struct {
	MergedAt time.Time `json:"mergedAt"`
}

func (w *abandonWorld) job(t *testing.T, id job.ID) reviewAnswer {
	t.Helper()

	var got reviewAnswer

	body := w.request(t, http.MethodGet, jobsPath+"/"+string(id), "", http.StatusOK)
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode the job: %v", err)
	}

	return got
}

// watched waits until the server recorded what a person did with the review request
// of the job id.
func (w *abandonWorld) watched(t *testing.T, id job.ID) reviewAnswer {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), abandonWait)
	defer cancel()

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	for {
		got := w.job(t, id)
		if got.State != string(job.StateAwaitingState) || !got.Delivery.MergedAt.IsZero() {
			return got
		}

		select {
		case <-ctx.Done():
			t.Fatalf("the server recorded no end of the review request: %+v", got)
		case <-tick.C:
		}
	}
}

// audited fails t unless the audit log has each text of want.
func (w *abandonWorld) audited(t *testing.T, want ...string) {
	t.Helper()

	log := string(w.request(t, http.MethodGet, "/api/audit/entries?organization=acme", "", http.StatusOK))
	for _, text := range want {
		if !strings.Contains(log, text) {
			t.Errorf("the audit log has no %q", text)
		}
	}
}

// TestReviewEndsBeforeTheRecord merges or closes the review request before the job
// records it. The one read after the delivery finds it.
func TestReviewEndsBeforeTheRecord(t *testing.T) {
	t.Parallel()

	for name, merges := range map[string]bool{"merge": true, "close": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newAbandonWorld(t)
			end, state, reason := w.fake.ClosePull, job.StateRejected, job.ReasonReviewClosed

			if merges {
				end, state, reason = w.fake.MergePull, job.StateAwaitingState, ""
			}

			w.beforeRecord = func() {
				if err := end(abandonRepo, 1); err != nil {
					t.Fatalf("end the review request: %v", err)
				}
			}

			id, _ := w.deliver(t)

			got := w.watched(t, id)
			if got.State != string(state) || got.Reason != reason || got.Delivery.MergedAt.IsZero() == merges {
				t.Errorf("job = %+v, want %s with the reason %q", got, state, reason)
			}

			w.audited(t, "housekeeping:job-reconcile")
		})
	}
}

// TestCancelFindsTheMerge cancels a job whose review request merged with no record.
// The cancel is refused, and the job records the merge.
func TestCancelFindsTheMerge(t *testing.T) {
	t.Parallel()

	// No runner takes the read after the delivery, so only the cancel can find it.
	w := newWriteBackWorld(t, func(srv *Server) { srv.writeBackExecutor, srv.writeBackReviews = nil, nil })
	id, _ := w.deliver(t)

	if err := w.fake.MergePull(abandonRepo, 1); err != nil {
		t.Fatalf("merge the review request: %v", err)
	}

	body := w.request(t, http.MethodPost, jobsPath+"/"+string(id)+"/cancel", "{}", http.StatusConflict)
	if !strings.Contains(string(body), "job.wrong-state") {
		t.Errorf("cancel = %s, want job.wrong-state", body)
	}

	got := w.job(t, id)
	if got.State != string(job.StateAwaitingState) || got.Delivery.MergedAt.IsZero() {
		t.Errorf("job = %+v, want awaiting-state with the time of the merge", got)
	}
}
