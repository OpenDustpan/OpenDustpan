package dustpan

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/tokenwarnsvc"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
)

// flakyAudit is an audit store whose first server entries fail.
type flakyAudit struct {
	audit.ServerStore

	mu      sync.Mutex
	fails   int
	entries []audit.Entry
}

func (a *flakyAudit) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.fails > 0 {
		a.fails--

		return audit.Entry{}, errAuditDown
	}

	a.entries = append(a.entries, e)

	return e, nil
}

// TestDeniedTokenWarningRunWritesOneEntry runs a denied warning job through the
// real runner. A denied run is final, so its retries write no more entries. A
// run whose entry the audit store did not keep is retried until the entry
// exists.
func TestDeniedTokenWarningRunWritesOneEntry(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		denial   error
		fails    int
		failures int
	}{
		"denied":                       {denial: identity.ErrDenied, fails: 0, failures: 1},
		"undecided":                    {denial: errTokenRead, fails: 0, failures: 1},
		"denied, first append failed":  {denial: identity.ErrDenied, fails: 1, failures: 2},
		"denied, second append failed": {denial: identity.ErrDenied, fails: 2, failures: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			entries := &flakyAudit{ServerStore: nil, mu: sync.Mutex{}, fails: tc.fails, entries: nil}
			op := runWarnings(t, entries, tc.denial)

			if op.State != durable.StateFailed || op.Failures != tc.failures {
				t.Fatalf("operation = %+v, want failed after %d failures", op, tc.failures)
			}

			entries.mu.Lock()
			defer entries.mu.Unlock()

			if n := len(entries.entries); n != 1 || entries.entries[0].Outcome != audit.OutcomeDenied {
				t.Fatalf("%d audit entries, want one with the outcome denied: %+v", n, entries.entries)
			}
		})
	}
}

// TestTokenWarningRunRetriesAnOrdinaryError runs a warning job whose token read
// fails. Only a denied run is final: the runner tries this one again until the
// limit, and it writes no denied entry.
func TestTokenWarningRunRetriesAnOrdinaryError(t *testing.T) {
	t.Parallel()

	entries := &flakyAudit{ServerStore: nil, mu: sync.Mutex{}, fails: 0, entries: nil}

	op := runWarnings(t, entries, nil)
	if op.State != durable.StateFailed || op.Failures != durable.DefaultMaxAttempts {
		t.Fatalf("operation = %+v, want failed after %d failures", op, durable.DefaultMaxAttempts)
	}

	entries.mu.Lock()
	defer entries.mu.Unlock()

	if n := len(entries.entries); n != 0 {
		t.Fatalf("%d audit entries, want none", n)
	}
}

// brokenTokens is a token store that always fails.
type brokenTokens struct{}

func (brokenTokens) List(context.Context, accesstoken.PageRequest) (accesstoken.Page, error) {
	var none accesstoken.Page

	return none, errTokenRead
}

func (brokenTokens) Get(context.Context, string) (accesstoken.Token, error) {
	var none accesstoken.Token

	return none, errTokenRead
}

// denyAll is an authorizer that answers err to each question.
type denyAll struct{ err error }

func (d denyAll) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return d.err
}

func (d denyAll) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	var none identity.Scope

	return none, d.err
}

// runWarnings starts one operation of the warning job with an authorizer that
// answers denial and a token store that fails, and returns the operation at its
// end.
func runWarnings(t *testing.T, entries *flakyAudit, denial error) durable.Operation {
	t.Helper()

	st := openScheduleChainStore(t)

	runAs, err := housekeepingPrincipalOf("token-sweep")
	if err != nil {
		t.Fatal(err)
	}

	outbox := st.Notifications()
	s := testServer(st.DurableOperations(), "one")

	s.tokenWarnings, err = tokenwarnsvc.New(tokenwarnsvc.Config{
		Tokens: brokenTokens{}, Owners: st, Outbox: outbox, Principal: runAs,
		Authorizer: denyAll{err: denial}, Audit: entries, Now: time.Now, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	return runToEnd(t, s.durable, s.tokenWarningKind())
}

// endingStore sends the result of the write that ends an operation as failed.
type endingStore struct {
	durable.Store

	ended chan error
}

// Fail implements durable.Store.
func (s endingStore) Fail(ctx context.Context, c durable.Claim, f durable.Failure) error {
	err := s.Store.Fail(ctx, c, f)
	if f.Final || err != nil {
		s.ended <- err
	}

	return err //nolint:wrapcheck // The runner compares the error of the store.
}

// runToEnd starts one operation of kind and runs it until it ends.
func runToEnd(t *testing.T, store durable.Store, kind durable.KindSpec) durable.Operation {
	t.Helper()

	ending := endingStore{Store: store, ended: make(chan error, 1)}

	runner, err := durable.NewRunner(durable.RunnerConfig{
		Store: ending, Owner: "one", Kinds: []durable.KindSpec{kind}, Lease: 10 * time.Second,
		RenewEvery: time.Second, PollEvery: 5 * time.Millisecond, MaxAttempts: durable.DefaultMaxAttempts,
		ExpiryLimit: 3, Backoff: durable.Backoff{Base: time.Millisecond, Max: 2 * time.Millisecond},
		ClaimBackoff: durable.Backoff{Base: 0, Max: 0}, WriteTimeout: time.Second, Deferred: nil,
		StopOnRenewalError: false, DeadlineReleaseLimit: 0, Logger: nil, Rand: func() float64 { return 0 },
	})
	if err != nil {
		t.Fatalf("runner: %v", err)
	}

	req := durable.StartRequest{Key: "tick-1", Kind: kind.Kind, Version: kind.Version, Input: nil}

	op, _, err := ending.Start(t.Context(), req)
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		runner.Run(ctx)
	}()

	defer func() {
		cancel()
		<-done
	}()

	select {
	case <-t.Context().Done():
		t.Fatalf("test context done: %v", t.Context().Err())
	case err = <-ending.ended:
		if err != nil {
			t.Fatalf("end the operation: %v", err)
		}
	}

	if op, err = store.Get(t.Context(), op.ID); err != nil {
		t.Fatalf("get: %v", err)
	}

	return op
}
