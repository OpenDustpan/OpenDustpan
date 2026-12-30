package runnerapi

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/runner"
)

// silentMembers is a member store that never answers a read of a runner: it
// returns when its context ends.
type silentMembers struct {
	runner.MemberStore
}

func (silentMembers) Runner(ctx context.Context, _ string) (runner.Runner, error) {
	<-ctx.Done()

	return runner.Runner{}, fmt.Errorf("read runner: %w", context.Cause(ctx))
}

// silentSessions is a session store that never answers a lookup of a claim.
type silentSessions struct {
	runner.SessionStore
}

func (silentSessions) LookupClaim(ctx context.Context, _ durable.Claim) (runner.ClaimRecord, error) {
	<-ctx.Done()

	return runner.ClaimRecord{}, fmt.Errorf("look up claim: %w", context.Cause(ctx))
}

// TestUnphasedEndRefusalFactsHaveADeadline sends a refused exit report to
// stores that never answer. The reads of the runner and of the claim must end
// at the deadline, with the placeholder job and no namespace, also when the
// client canceled the request first. The test fails when the deadline is
// removed: the reads then wait for ever, and synctest reports a deadlock.
func TestUnphasedEndRefusalFactsHaveADeadline(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var h Handler

		h.members, h.handoffs = silentMembers{MemberStore: nil}, silentSessions{SessionStore: nil}
		h.logger = slog.New(slog.DiscardHandler)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		ns, jobID := h.unphasedEndRefusalFacts(ctx, lateSessionOf(&runner.Session{
			ID: "ses-1", Kind: runner.SessionKindLauncher, Operation: "op-1", Token: 1, Runner: "rn-1",
			Key: runner.Key{Public: nil, CreatedAt: time.Time{}}, CreatedAt: time.Time{}, StepUser: nil,
		}))

		if ns != "" || jobID != "(unknown)" {
			t.Fatalf("facts = %q %q, want no namespace and the placeholder job", ns, jobID)
		}
	})
}

// serverEntries is an audit store that keeps the entries of the installation
// scope. It refuses an entry for a namespace.
type serverEntries struct {
	audit.Store

	mu      sync.Mutex
	entries []audit.Entry
}

func (s *serverEntries) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.entries = append(s.entries, e)

	return e, nil
}

// TestUnphasedEndRefusalWritesItsEntryAtTheDeadline sends a refused exit report,
// from a client that canceled the request, to stores that never answer. The
// reads must end after at most endRefusalReadTimeout, and the refusal must
// still write its denied entry, with the placeholder job, in the installation
// scope. The test fails when the deadline grows or when the expiry drops the
// entry.
func TestUnphasedEndRefusalWritesItsEntryAtTheDeadline(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := &serverEntries{Store: nil, mu: sync.Mutex{}, entries: nil}

		rec, err := refusal.New(nil, store, nil, slog.New(slog.DiscardHandler), nil)
		if err != nil {
			t.Fatalf("recorder: %v", err)
		}

		var h Handler

		h.members, h.handoffs = silentMembers{MemberStore: nil}, silentSessions{SessionStore: nil}
		h.logger, h.refusals = slog.New(slog.DiscardHandler), rec

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		r := httptest.NewRequestWithContext(
			ctx, http.MethodPost, "/runner/v1/sessions/ses-1/steps/plan/end", http.NoBody,
		)

		var c call

		c.session = runner.Session{
			ID: "ses-1", Kind: runner.SessionKindLauncher, Operation: "op-1", Token: 1, Runner: "rn-1",
			Key: runner.Key{Public: nil, CreatedAt: time.Time{}}, CreatedAt: time.Time{}, StepUser: nil,
		}

		// The fake clock of the bubble runs to the bound, and every goroutine
		// that can run then has run. The refusal must have ended by then.
		done := make(chan struct{})

		go func() {
			defer close(done)

			h.recordUnphasedEndRefusal(r, &c, "lost-claim")
		}()

		bound := time.NewTimer(endRefusalReadTimeout)
		defer bound.Stop()

		<-bound.C
		synctest.Wait()

		select {
		case <-done:
		default:
			t.Fatalf("the refusal did not end at the bound of %v", endRefusalReadTimeout)
		}

		store.mu.Lock()
		defer store.mu.Unlock()

		if len(store.entries) != 1 {
			t.Fatalf("entries = %d, want 1", len(store.entries))
		}

		e := store.entries[0]
		if e.Outcome != audit.OutcomeDenied || e.Action != string(actionStepEndRefused) ||
			!strings.Contains(e.Reason, "job (unknown)") || !strings.Contains(e.Reason, "reason lost-claim") {
			t.Fatalf("entry = %+v, want a denied exit report entry with the placeholder job", e)
		}
	})
}

// ctxMembers is a member store that answers a runner of namespace acme while
// its context is live, and the error of the context when it is done.
type ctxMembers struct {
	runner.MemberStore
}

func (ctxMembers) Runner(ctx context.Context, id string) (runner.Runner, error) {
	if err := ctx.Err(); err != nil {
		return runner.Runner{}, fmt.Errorf("read runner: %w", err)
	}

	var rn runner.Runner

	rn.ID, rn.Namespace = id, "acme"

	return rn, nil
}

// ctxSessions is a session store that answers the claim of job-1 while its
// context is live, and the error of the context when it is done.
type ctxSessions struct {
	runner.SessionStore
}

func (ctxSessions) LookupClaim(ctx context.Context, _ durable.Claim) (runner.ClaimRecord, error) {
	if err := ctx.Err(); err != nil {
		return runner.ClaimRecord{}, fmt.Errorf("look up claim: %w", err)
	}

	var rec runner.ClaimRecord

	rec.Job = "job-1"

	return rec, nil
}

// TestUnphasedEndRefusalFactsOutliveTheClient sends a refused exit report from a
// client that canceled the request. The reads must still give the namespace
// and the job. The test fails when the reads use the context of the request.
func TestUnphasedEndRefusalFactsOutliveTheClient(t *testing.T) {
	t.Parallel()

	var h Handler

	h.members, h.handoffs = ctxMembers{MemberStore: nil}, ctxSessions{SessionStore: nil}
	h.logger = slog.New(slog.DiscardHandler)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	ns, jobID := h.unphasedEndRefusalFacts(ctx, lateSessionOf(&runner.Session{
		ID: "ses-1", Kind: runner.SessionKindLauncher, Operation: "op-1", Token: 1, Runner: "rn-1",
		Key: runner.Key{Public: nil, CreatedAt: time.Time{}}, CreatedAt: time.Time{}, StepUser: nil,
	}))

	if ns != "acme" || jobID != "job-1" {
		t.Fatalf("facts = %q %q, want acme and job-1", ns, jobID)
	}
}
