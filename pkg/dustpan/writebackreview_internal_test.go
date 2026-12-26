package dustpan

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e/githubfake"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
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

// hook sends the event action of the pull request 1, signed with secret.
func (w *abandonWorld) hook(t *testing.T, action githubfake.ReviewAction, secret string) {
	t.Helper()

	reg, err := w.cfg.gitHost.store.GetRegistration(t.Context(), forge.KindGitHub)
	if err != nil {
		t.Fatalf("read the registration: %v", err)
	}

	var pr githubfake.PullRequest

	pr.Number = 1
	ev := w.fake.PullRequestEvent(action, abandonRepo, pr, githubfake.Sender{ID: 5, Login: "octo"})
	d := w.fake.NewDelivery(githubfake.Hook{ID: 1, Secret: []byte(secret)}, ev)

	sent, err := w.fake.SendVia(t.Context(), http.DefaultClient, w.url+"/webhooks/"+reg.HookID, d)
	if err != nil || sent.Status != http.StatusNoContent {
		t.Fatalf("delivery = %d, %v; want 204", sent.Status, err)
	}
}

// TestEventRecordsTheEnd sends the event of a merge and of a close. The job records
// what the Git host says.
func TestEventRecordsTheEnd(t *testing.T) {
	t.Parallel()

	for name, merges := range map[string]bool{"merge": true, "close": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newAbandonWorld(t)
			id, _ := w.deliver(t)
			w.watchDone(t, id)

			end, state := w.fake.ClosePull, job.StateRejected
			if merges {
				end, state = w.fake.MergePull, job.StateAwaitingState
			}

			if err := end(abandonRepo, 1); err != nil {
				t.Fatalf("end the review request: %v", err)
			}

			w.hook(t, githubfake.ReviewClosed, eventSecret())

			if got := w.watched(t, id); got.State != string(state) || got.Delivery.MergedAt.IsZero() == merges {
				t.Errorf("job = %+v, want %s", got, state)
			}
		})
	}
}

// watchDone waits until the read after the delivery of the job id ended.
func (w *abandonWorld) watchDone(t *testing.T, id job.ID) {
	t.Helper()

	w.operationDone(t, durable.StartRequest{
		Key: job.FollowUpKey(id, job.KindReviewWatch), Kind: job.KindReviewWatch, Version: 1, Input: nil,
	})
}

// operationDone waits until the operation of req, which exists, succeeded.
func (w *abandonWorld) operationDone(t *testing.T, req durable.StartRequest) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), abandonWait)
	defer cancel()

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	for {
		op, created, err := w.cfg.durableStore.Start(ctx, req)
		if err != nil || created {
			t.Fatalf("the operation %s was not there: %v", req.Key, err)
		}

		if op.State == durable.StateSucceeded {
			return
		}

		select {
		case <-ctx.Done():
			t.Fatalf("the operation %s is %s", req.Key, op.State)
		case <-tick.C:
		}
	}
}

// TestServerStartFindsTheMerge merges while no event arrives, and starts a runs what a
// server runs at its start. The catch-up read records the merge.
func TestServerStartFindsTheMerge(t *testing.T) {
	t.Parallel()

	w := newAbandonWorld(t)
	id, _ := w.deliver(t)
	w.watchDone(t, id)

	if err := w.fake.MergePull(abandonRepo, 1); err != nil {
		t.Fatalf("merge the review request: %v", err)
	}

	if got := w.job(t, id); !got.Delivery.MergedAt.IsZero() {
		t.Fatalf("job = %+v, want no merge before the start of the server", got)
	}

	ctx, cancel := context.WithCancel(t.Context())

	var sweeps sync.WaitGroup

	if err := w.srv.startWriteBack(ctx, &sweeps); err != nil {
		t.Fatalf("start the write-back: %v", err)
	}

	t.Cleanup(sweeps.Wait)
	t.Cleanup(cancel)

	if got := w.watched(t, id); got.State != string(job.StateAwaitingState) || got.Delivery.MergedAt.IsZero() {
		t.Errorf("job = %+v, want awaiting-state with the time of the merge", got)
	}
}
