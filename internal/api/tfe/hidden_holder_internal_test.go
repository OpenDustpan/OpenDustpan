package tfe

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/holdername"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestWriteErrorHidesTheHolder sends each refusal of the domain that names a holder
// straight to writeError, as if no handler had looked at it. The answer to a job
// token and to a request with no caller has the job of the lock and never the
// holder. The answer to a person keeps the text of the domain.
func TestWriteErrorHidesTheHolder(t *testing.T) {
	t.Parallel()

	job := testPerson()
	job.JobID, job.Credential = "job-1", identity.CredentialJobToken

	for _, sentinel := range []error{
		workspace.ErrLocked, workspace.ErrLockedByOther, workspace.ErrLockTokenMismatch, workspace.ErrLockMismatch,
	} {
		t.Run(sentinel.Error(), func(t *testing.T) {
			t.Parallel()

			checkHiddenHolder(holdername.WithCaller(t.Context(), job), t, sentinel)
			checkHiddenHolder(t.Context(), t, sentinel)

			body := answerOf(holdername.WithCaller(t.Context(), testPerson()), heldByAlice(sentinel, ""))
			if !strings.Contains(body, "restore ws-1: "+sentinel.Error()+" by alice") {
				t.Errorf("the answer to the person has not the text of the domain: %s", body)
			}
		})
	}
}

// checkHiddenHolder checks the answer to the caller of ctx for a lock with a job and
// for a lock with none.
func checkHiddenHolder(ctx context.Context, t *testing.T, sentinel error) {
	t.Helper()

	for lockJob, want := range map[string]string{"": holdername.Other, "job-3": "job-3"} {
		body := answerOf(ctx, heldByAlice(sentinel, lockJob))
		if strings.Contains(body, "alice") || !strings.Contains(body, sentinel.Error()+": held by "+want) {
			t.Errorf("answer = %s, want the refusal with %s and not the holder", body, want)
		}
	}
}

// TestWriteErrorKeepsATextWithNoHolder proves that a refusal that names no holder
// keeps its text for each caller.
func TestWriteErrorKeepsATextWithNoHolder(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf("finalize state sv-1: %w", workspace.ErrLockedByOther)

	if body := answerOf(t.Context(), err); !strings.Contains(body, "finalize state sv-1") {
		t.Errorf("answer = %s, want the text of the error", body)
	}
}

// heldByAlice returns the refusal of the domain for a lock that alice holds with the
// job lockJob.
func heldByAlice(sentinel error, lockJob string) error {
	return fmt.Errorf("restore ws-1: %w", &workspace.LockRefusedError{
		Lock: workspace.Lock{
			LockedAt: time.Unix(1, 0), ID: "lock-1", Holder: "alice", Reason: "", TokenID: "", JobID: lockJob,
		},
		Err: fmt.Errorf("%w by alice", sentinel),
	})
}

// answerOf returns the body that writeError answers for err.
func answerOf(ctx context.Context, err error) string {
	var h Handler

	h.logger = slog.New(slog.DiscardHandler)

	rec := httptest.NewRecorder()
	h.writeError(ctx, rec, err)

	if rec.Code != http.StatusConflict {
		return fmt.Sprintf("status %d", rec.Code)
	}

	return rec.Body.String()
}
