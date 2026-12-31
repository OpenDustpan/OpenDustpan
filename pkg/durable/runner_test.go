package durable_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/durable/durabletest"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	testKind   durable.Kind = "export"
	testLease               = 300 * time.Millisecond
	testRenew               = 50 * time.Millisecond
	testPoll                = 10 * time.Millisecond
	settleWait              = 10 * time.Second
)

var (
	errStepBroke = errors.New("step broke")
	errNetwork   = errors.New("network unreachable")
	errPaused    = errors.New("installation paused")
	errGap       = errors.New("database gap")
)

// recorder counts the runs of each step.
type recorder struct {
	mu   sync.Mutex
	runs map[string]int
}

func newRecorder() *recorder {
	return &recorder{mu: sync.Mutex{}, runs: map[string]int{}}
}

func (r *recorder) step(name string, fn durable.StepFunc) durable.Step {
	return durable.Step{Name: name, Run: func(ctx context.Context, sc durable.StepContext) ([]byte, error) {
		r.mu.Lock()
		r.runs[name]++
		r.mu.Unlock()

		if fn == nil {
			return []byte("result-" + name), nil
		}

		return fn(ctx, sc)
	}}
}

func (r *recorder) count(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.runs[name]
}

// testConfig is the config of the test runners: short durations, 3
// attempts, no jitter.
func testConfig(store durable.Store, owner string, steps ...durable.Step) durable.RunnerConfig {
	return durable.RunnerConfig{
		Store: store,
		Owner: owner,
		Kinds: []durable.KindSpec{
			{Kind: testKind, Version: 1, MinVersion: 1, Steps: steps, EndStuck: nil},
		},
		Lease:                testLease,
		RenewEvery:           testRenew,
		PollEvery:            testPoll,
		MaxAttempts:          3,
		ExpiryLimit:          3,
		Backoff:              durable.Backoff{Base: 10 * time.Millisecond, Max: 20 * time.Millisecond},
		ClaimBackoff:         durable.Backoff{Base: 0, Max: 0},
		WriteTimeout:         time.Second,
		Deferred:             nil,
		StopOnRenewalError:   false,
		DeadlineReleaseLimit: 0,
		Logger:               nil,
		Rand:                 func() float64 { return 0 },
	}
}

func newRunner(t *testing.T, cfg durable.RunnerConfig) *durable.Runner {
	t.Helper()

	r, err := durable.NewRunner(cfg)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	return r
}

func newTestRunner(t *testing.T, store durable.Store, owner string, steps ...durable.Step) *durable.Runner {
	t.Helper()

	return newRunner(t, testConfig(store, owner, steps...))
}

// runInBackground runs r until the test ends, and waits for Run to return
// before the test ends. The returned function stops r and waits.
func runInBackground(t *testing.T, r *durable.Runner) func() {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())

	var wg sync.WaitGroup

	wg.Go(func() { r.Run(ctx) })

	stop := func() {
		cancel()
		wg.Wait()
	}

	t.Cleanup(stop)

	return stop
}

func startVersion(t *testing.T, store durable.Store, key string, version int) durable.Operation {
	t.Helper()

	req := durable.StartRequest{Key: key, Kind: testKind, Version: version, Input: []byte("in")}

	op, _, err := store.Start(t.Context(), req)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	return op
}

func start(t *testing.T, store durable.Store, key string) durable.Operation {
	t.Helper()

	return startVersion(t, store, key, 1)
}

// waitFor polls the operation until cond holds, and fails after settleWait.
func waitFor(
	t *testing.T, store durable.Store, id durable.ID, what string, cond func(durable.Operation) bool,
) durable.Operation {
	t.Helper()

	deadline := time.Now().Add(settleWait)

	for {
		op, err := store.Get(t.Context(), id)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}

		if cond(op) {
			return op
		}

		if time.Now().After(deadline) {
			t.Fatalf("operation did not become %s within %v: %+v", what, settleWait, op)
		}

		pause(t, testPoll)
	}
}

func inState(s durable.State) func(durable.Operation) bool {
	return func(op durable.Operation) bool { return op.State == s }
}

func mustGet(t *testing.T, store durable.Store, id durable.ID) durable.Operation {
	t.Helper()

	op, err := store.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	return op
}

func pause(t *testing.T, d time.Duration) {
	t.Helper()

	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-t.Context().Done():
	case <-timer.C:
	}
}

// blockUntilDone is a step that signals started and blocks until its
// context ends.
func blockUntilDone(name string, started chan<- struct{}) durable.Step {
	return durable.Step{Name: name, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
		close(started)
		<-ctx.Done()

		return nil, ctx.Err()
	}}
}

// countingStore counts the writes that end an attempt and can replace
// Extend and Complete.
type countingStore struct {
	durable.Store

	extend    func(context.Context, durable.Claim, time.Duration) (durable.Claim, error)
	complete  func(context.Context, durable.Claim) error
	completes atomic.Int32
	fails     atomic.Int32
	releases  atomic.Int32
	failures  chan durable.Failure
}

func newCountingStore(inner durable.Store) *countingStore {
	return &countingStore{
		Store: inner, extend: nil, complete: nil,
		completes: atomic.Int32{}, fails: atomic.Int32{}, releases: atomic.Int32{},
		failures: make(chan durable.Failure, 16),
	}
}

func (s *countingStore) Extend(ctx context.Context, c durable.Claim, lease time.Duration) (durable.Claim, error) {
	if s.extend != nil {
		return s.extend(ctx, c, lease)
	}

	return s.Store.Extend(ctx, c, lease)
}

func (s *countingStore) Complete(ctx context.Context, c durable.Claim) error {
	s.completes.Add(1)

	if s.complete != nil {
		return s.complete(ctx, c)
	}

	return s.Store.Complete(ctx, c)
}

func (s *countingStore) Fail(ctx context.Context, c durable.Claim, f durable.Failure) error {
	s.fails.Add(1)
	s.failures <- f

	return s.Store.Fail(ctx, c, f)
}

func (s *countingStore) Release(ctx context.Context, c durable.Claim) error {
	s.releases.Add(1)

	return s.Store.Release(ctx, c)
}

func (s *countingStore) ReleaseAtDeadline(ctx context.Context, c durable.Claim) error {
	s.releases.Add(1)

	return s.Store.ReleaseAtDeadline(ctx, c)
}

func (s *countingStore) ends() int32 {
	return s.completes.Load() + s.fails.Load() + s.releases.Load()
}

func TestNewRunnerValidates(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	ok := durable.Step{Name: "a", Run: func(context.Context, durable.StepContext) ([]byte, error) { return nil, nil }}

	with := func(change func(*durable.RunnerConfig)) durable.RunnerConfig {
		cfg := testConfig(store, "a", ok)
		change(&cfg)

		return cfg
	}

	cases := map[string]durable.RunnerConfig{
		"no store": with(func(c *durable.RunnerConfig) { c.Store = nil }),
		"no owner": with(func(c *durable.RunnerConfig) { c.Owner = "" }),
		"no kind":  with(func(c *durable.RunnerConfig) { c.Kinds = nil }),
		"no steps": with(func(c *durable.RunnerConfig) { c.Kinds[0].Steps = nil }),
		"step no func": with(func(c *durable.RunnerConfig) {
			c.Kinds[0].Steps = []durable.Step{{Name: "a", Run: nil}}
		}),
		"duplicate record-only step": with(func(c *durable.RunnerConfig) {
			c.Kinds[0].Steps = []durable.Step{ok, durable.RecordOnly("a")}
		}),
		"record-only step no name": with(func(c *durable.RunnerConfig) {
			c.Kinds[0].Steps = []durable.Step{ok, durable.RecordOnly("")}
		}),
		"reserved step name": with(func(c *durable.RunnerConfig) {
			c.Kinds[0].Steps = []durable.Step{{Name: durable.StepFailed, Run: ok.Run}}
		}),
		"duplicate step": with(func(c *durable.RunnerConfig) { c.Kinds[0].Steps = []durable.Step{ok, ok} }),
		"duplicate kind": with(func(c *durable.RunnerConfig) { c.Kinds = append(slices.Clone(c.Kinds), c.Kinds...) }),
		"min version above version": with(func(c *durable.RunnerConfig) {
			c.Kinds[0].Version, c.Kinds[0].MinVersion = 1, 2
		}),
		"negative min version": with(func(c *durable.RunnerConfig) { c.Kinds[0].MinVersion = -1 }),
		"renewal not below half the lease": with(func(c *durable.RunnerConfig) {
			c.Lease, c.RenewEvery = time.Second, time.Second/2
		}),
	}

	for name, cfg := range cases {
		if _, err := durable.NewRunner(cfg); !errors.Is(err, durable.ErrInvalid) {
			t.Errorf("%s: NewRunner error = %v, want ErrInvalid", name, err)
		}
	}
}

func TestRunnerStartRequestCarriesTheVersion(t *testing.T) {
	t.Parallel()

	r := newTestRunner(t, durabletest.NewMem().Store(), "a", newRecorder().step("one", nil))

	req, err := r.StartRequest(testKind, "k", []byte("in"))
	if err != nil || req.Version != 1 || req.Kind != testKind || req.Key != "k" {
		t.Fatalf("StartRequest = %+v, %v; want version 1 of the registered kind", req, err)
	}

	if _, err := r.StartRequest("other", "k", nil); !errors.Is(err, durable.ErrInvalid) {
		t.Fatalf("StartRequest of a kind that is not registered: error = %v, want ErrInvalid", err)
	}
}

func TestRunnerRunsStepsInOrder(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	rec := newRecorder()

	var seen []string

	second := rec.step("two", func(_ context.Context, sc durable.StepContext) ([]byte, error) {
		got, ok := sc.Operation.Step("one")
		seen = append(seen, fmt.Sprintf("%v %s %s", ok, got.Result, sc.Fence.Step))

		return []byte("result-two"), nil
	})

	r := newTestRunner(t, store, "a", rec.step("one", nil), second)
	op := start(t, store, "k")

	if err := r.RunOnce(t.Context()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	got := waitFor(t, store, op.ID, "succeeded", inState(durable.StateSucceeded))

	if names := stepNames(got); strings.Join(names, ",") != "one,two" {
		t.Fatalf("recorded steps = %v, want one,two", names)
	}

	if len(seen) != 1 || seen[0] != "true result-one two" {
		t.Fatalf("step two saw %v, want the result of step one and its own fence", seen)
	}

	if err := r.RunOnce(t.Context()); !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("RunOnce with no work: error = %v, want ErrNoWork", err)
	}
}

func TestRunnerLeavesAnUnregisteredKindPending(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	req := durable.StartRequest{Key: "k", Kind: "other", Version: 1, Input: nil}

	op, _, err := store.Start(t.Context(), req)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	r := newTestRunner(t, store, "a", newRecorder().step("one", nil))

	if err := r.RunOnce(t.Context()); !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("RunOnce with only an operation of another kind: error = %v, want ErrNoWork", err)
	}

	if got := mustGet(t, store, op.ID); got.State != durable.StatePending || got.Attempt != 0 {
		t.Fatalf("operation of a kind that is not registered = %+v, want pending and never claimed", got)
	}
}

func TestRunnerSkipsRecordedStepAfterTakeover(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	op := start(t, store, "k")

	// An older holder recorded step one and stopped.
	old, err := store.Claim(t.Context(), durable.ClaimRequest{
		Owner: "old", Kinds: []durable.Kind{testKind}, MaxVersions: nil, Lease: testLease,
		TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	if err := store.RecordStep(t.Context(), old.Claim.Step("one"), []byte("old-one")); err != nil {
		t.Fatalf("RecordStep: %v", err)
	}

	rec := newRecorder()
	runInBackground(t, newTestRunner(t, store, "new", rec.step("one", nil), rec.step("two", nil)))

	got := waitFor(t, store, op.ID, "succeeded", inState(durable.StateSucceeded))

	if rec.count("one") != 0 || rec.count("two") != 1 {
		t.Fatalf("runs after takeover: one %d, two %d; want 0 and 1", rec.count("one"), rec.count("two"))
	}

	if res, _ := got.Step("one"); string(res.Result) != "old-one" {
		t.Fatalf("result of step one = %q, want the result of the older holder", res.Result)
	}
}

func TestRunnerUsesTheRecordedResultOfAStepThatItsWriteRecorded(t *testing.T) {
	t.Parallel()

	mem := durabletest.NewMem()
	store := mem.Store()
	domain := mem.Harness().Domain

	ns, err := domain.CreateNamespace(t.Context(), "ns")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	write := durable.Step{Name: "one", Run: func(ctx context.Context, sc durable.StepContext) ([]byte, error) {
		err := domain.WriteStep(ctx, sc.Fence, ns, "v", durabletest.Hooks{Before: nil, After: nil})

		return []byte("not-recorded"), err
	}}

	var seen []byte

	read := durable.Step{Name: "two", Run: func(_ context.Context, sc durable.StepContext) ([]byte, error) {
		rec, _ := sc.Operation.Step("one")
		seen = rec.Result

		return nil, nil
	}}

	op := start(t, store, "k")

	if err := newTestRunner(t, store, "a", write, read).RunOnce(t.Context()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	waitFor(t, store, op.ID, "succeeded", inState(durable.StateSucceeded))

	if seen != nil {
		t.Fatalf("step two saw result %q of step one, want the recorded result (none)", seen)
	}
}

// failingGet answers every Get with a network error.
type failingGet struct {
	durable.Store
}

func (failingGet) Get(context.Context, durable.ID) (durable.Operation, error) {
	return durable.Operation{}, errNetwork
}

func TestRunnerFailsTheAttemptWhenTheRecordedResultCannotBeRead(t *testing.T) {
	t.Parallel()

	mem := durabletest.NewMem()
	inner := mem.Store()
	domain := mem.Harness().Domain

	ns, err := domain.CreateNamespace(t.Context(), "ns")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	rec := newRecorder()
	write := rec.step("one", func(ctx context.Context, sc durable.StepContext) ([]byte, error) {
		return nil, domain.WriteStep(ctx, sc.Fence, ns, "v", durabletest.Hooks{Before: nil, After: nil})
	})

	op := start(t, inner, "k")

	err = newTestRunner(t, failingGet{Store: inner}, "a", write, rec.step("two", nil)).RunOnce(t.Context())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	got := mustGet(t, inner, op.ID)
	if got.State != durable.StatePending || got.Failures != 1 || rec.count("two") != 0 {
		t.Fatalf("operation = %+v, two ran %d times; want a retry that is not final, with step two not run", got,
			rec.count("two"))
	}
}

func TestRunnerRetriesThenSucceeds(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()

	var calls atomic.Int32

	flaky := newRecorder().step("one", func(context.Context, durable.StepContext) ([]byte, error) {
		if calls.Add(1) == 1 {
			return nil, errStepBroke
		}

		return nil, nil
	})

	op := start(t, store, "k")
	runInBackground(t, newTestRunner(t, store, "a", flaky))

	got := waitFor(t, store, op.ID, "succeeded", inState(durable.StateSucceeded))
	if got.Failures != 1 || !strings.Contains(got.LastError, errStepBroke.Error()) {
		t.Fatalf("operation after a retry = %+v, want 1 failure and the first error kept", got)
	}
}

func TestRunnerPassesTheBackoffDelayToFail(t *testing.T) {
	t.Parallel()

	store := newCountingStore(durabletest.NewMem().Store())
	broken := newRecorder().step("one", func(context.Context, durable.StepContext) ([]byte, error) {
		return nil, errStepBroke
	})

	start(t, store, "k")

	if err := newTestRunner(t, store, "a", broken).RunOnce(t.Context()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	// Backoff 10 ms for the first failure, and the jitter source 0 gives
	// the lower half: 5 ms.
	if f := <-store.failures; f.RetryAfter != 5*time.Millisecond || f.Final {
		t.Fatalf("Fail got %+v, want a retry after 5 ms that is not final", f)
	}
}

func TestRunnerFailsAfterMaxAttempts(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	rec := newRecorder()
	broken := rec.step("one", func(context.Context, durable.StepContext) ([]byte, error) { return nil, errStepBroke })

	op := start(t, store, "k")
	runInBackground(t, newTestRunner(t, store, "a", broken))

	got := waitFor(t, store, op.ID, "failed", inState(durable.StateFailed))
	if got.Failures != 3 || rec.count("one") != 3 || !strings.Contains(got.LastError, "step broke") {
		t.Fatalf("operation = %+v after %d runs, want failed after 3 failures with the step error", got,
			rec.count("one"))
	}
}

func TestRunnerReleasesDoNotUseUpAttempts(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	op := start(t, store, "k")

	// Five holders release the operation, as at five restarts.
	for range 5 {
		held, err := store.Claim(t.Context(), durable.ClaimRequest{
			Owner: "restarting", Kinds: []durable.Kind{testKind}, MaxVersions: nil, Lease: testLease,
			TakeCanceled: false,
		})
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}

		if err := store.Release(t.Context(), held.Claim); err != nil {
			t.Fatalf("Release: %v", err)
		}
	}

	var calls atomic.Int32

	flaky := newRecorder().step("one", func(context.Context, durable.StepContext) ([]byte, error) {
		if calls.Add(1) == 1 {
			return nil, errStepBroke
		}

		return nil, nil
	})

	runInBackground(t, newTestRunner(t, store, "a", flaky))

	got := waitFor(t, store, op.ID, "succeeded", inState(durable.StateSucceeded))
	if got.Attempt != 7 || got.Failures != 1 {
		t.Fatalf("operation = %+v, want success after 5 releases and 1 failure", got)
	}
}

// TestRunnerDefersAStepErrorWithoutAFailure proves that a step error that
// Deferred names releases the operation with no failure: it waits through
// more attempts than MaxAttempts allows, and then succeeds with no failure
// counted.
func TestRunnerDefersAStepErrorWithoutAFailure(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()

	var calls atomic.Int32

	paused := newRecorder().step("one", func(context.Context, durable.StepContext) ([]byte, error) {
		if calls.Add(1) <= 6 {
			return nil, fmt.Errorf("write: %w", errPaused)
		}

		return nil, nil
	})

	cfg := testConfig(store, "a", paused)
	cfg.Deferred = func(err error) bool { return errors.Is(err, errPaused) }

	op := start(t, store, "k")
	runInBackground(t, newRunner(t, cfg))

	got := waitFor(t, store, op.ID, "succeeded", inState(durable.StateSucceeded))
	if got.Failures != 0 || got.Attempt != 7 {
		t.Fatalf("operation = %+v, want success after 6 deferred attempts with no failure", got)
	}
}

// TestRunnerCountsAnErrorThatIsNotDeferred proves that the same step error
// counts as a failure when Deferred names nothing.
func TestRunnerCountsAnErrorThatIsNotDeferred(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	paused := newRecorder().step("one", func(context.Context, durable.StepContext) ([]byte, error) {
		return nil, errPaused
	})

	cfg := testConfig(store, "a", paused)
	cfg.Deferred = func(err error) bool { return errors.Is(err, errStepBroke) }

	op := start(t, store, "k")
	runInBackground(t, newRunner(t, cfg))

	got := waitFor(t, store, op.ID, "failed", inState(durable.StateFailed))
	if got.Failures != 3 {
		t.Fatalf("operation = %+v, want failed after 3 failures", got)
	}
}

func TestRunnerPermanentErrorFailsAtOnce(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	rec := newRecorder()
	final := rec.step("one", func(context.Context, durable.StepContext) ([]byte, error) {
		return nil, durable.Permanent(errStepBroke)
	})

	op := start(t, store, "k")

	if err := newTestRunner(t, store, "a", final).RunOnce(t.Context()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	got := waitFor(t, store, op.ID, "failed", inState(durable.StateFailed))
	if got.Failures != 1 || rec.count("one") != 1 {
		t.Fatalf("operation = %+v, want failed after one attempt", got)
	}
}

func TestRunnerFailsAPanicAndStops(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	rec := newRecorder()
	panicking := rec.step("one", func(context.Context, durable.StepContext) ([]byte, error) {
		panic("index out of range")
	})

	op := start(t, store, "k")

	if err := newTestRunner(t, store, "a", panicking, rec.step("two", nil)).RunOnce(t.Context()); err != nil {
		t.Fatalf("RunOnce after a panic: %v", err)
	}

	got := mustGet(t, store, op.ID)
	if got.State != durable.StateFailed || !strings.Contains(got.LastError, `"one"`) ||
		!strings.Contains(got.LastError, "index out of range") || rec.count("two") != 0 {
		t.Fatalf("operation after a panic = %+v, want failed with the step and the panic value", got)
	}
}

func TestRunnerFailsAfterTheExpiryLimit(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	rec := newRecorder()
	op := start(t, store, "k")

	// Three holders claim with a short lease and stop with no end write.
	for range 3 {
		waitFor(t, store, op.ID, "claimable", func(durable.Operation) bool {
			_, err := store.Claim(t.Context(), durable.ClaimRequest{
				Owner: "crashing", Kinds: []durable.Kind{testKind}, MaxVersions: nil, Lease: 50 * time.Millisecond,
				TakeCanceled: false,
			})

			return err == nil
		})
	}

	runInBackground(t, newTestRunner(t, store, "a", rec.step("one", nil)))

	got := waitFor(t, store, op.ID, "failed", inState(durable.StateFailed))
	if got.Expiries != 3 || rec.count("one") != 0 || !strings.Contains(got.LastError, "3 holders stopped") {
		t.Fatalf("operation = %+v, want failed at the third expiry with no step run", got)
	}
}

func TestRunnerDoesNotClaimANewerVersion(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	rec := newRecorder()
	op := startVersion(t, store, "k", 2)

	err := newTestRunner(t, store, "a", rec.step("one", nil)).RunOnce(t.Context())
	if !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("RunOnce with only a newer version: error = %v, want ErrNoWork", err)
	}

	if got := mustGet(t, store, op.ID); got.State != durable.StatePending || got.Attempt != 0 || rec.count("one") != 0 {
		t.Fatalf("operation of a newer version = %+v, want pending and never claimed", got)
	}
}

// unlimitedClaims drops the version limits of each claim, as a store that
// does not follow them.
type unlimitedClaims struct {
	durable.Store
}

func (s unlimitedClaims) Claim(ctx context.Context, req durable.ClaimRequest) (durable.Operation, error) {
	req.MaxVersions = nil

	return s.Store.Claim(ctx, req)
}

func TestRunnerReleasesANewerVersionThatTheStoreGave(t *testing.T) {
	t.Parallel()

	store := unlimitedClaims{Store: durabletest.NewMem().Store()}
	rec := newRecorder()
	op := startVersion(t, store, "k", 2)

	err := newTestRunner(t, store, "a", rec.step("one", nil)).RunOnce(t.Context())
	if !errors.Is(err, durable.ErrNewerVersion) {
		t.Fatalf("RunOnce of a newer version: error = %v, want ErrNewerVersion", err)
	}

	got := mustGet(t, store, op.ID)
	if got.State != durable.StatePending || got.Failures != 0 || rec.count("one") != 0 {
		t.Fatalf("operation of a newer version = %+v, want pending with no failure and no step run", got)
	}
}

func TestRunnerFailsAnOlderVersion(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	rec := newRecorder()
	op := startVersion(t, store, "k", 0)

	if err := newTestRunner(t, store, "a", rec.step("one", nil)).RunOnce(t.Context()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	got := mustGet(t, store, op.ID)
	if got.State != durable.StateFailed || !strings.Contains(got.LastError, "version 0") ||
		!strings.Contains(got.LastError, "runs 1 to 1") || rec.count("one") != 0 {
		t.Fatalf("operation of an older version = %+v, want failed with both versions named", got)
	}
}

func TestRunnerFailsUnknownStep(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	op := start(t, store, "k")

	old, err := store.Claim(t.Context(), durable.ClaimRequest{
		Owner: "old", Kinds: []durable.Kind{testKind}, MaxVersions: nil, Lease: testLease,
		TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	if err := store.RecordStep(t.Context(), old.Claim.Step("renamed"), nil); err != nil {
		t.Fatalf("RecordStep: %v", err)
	}

	rec := newRecorder()
	runInBackground(t, newTestRunner(t, store, "new", rec.step("one", nil)))

	got := waitFor(t, store, op.ID, "failed", inState(durable.StateFailed))
	if got.Failures != 1 || rec.count("one") != 0 || !strings.Contains(got.LastError, `"renamed"`) {
		t.Fatalf("operation = %+v, want failed at once with an error that names the step", got)
	}
}

// TestRunnerNeverRunsARecordOnlyStep proves that an operation ends with no
// record of a record-only step, and that a worker that takes over an
// operation with that record runs its steps and can read it.
func TestRunnerNeverRunsARecordOnlyStep(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	plain := start(t, store, "plain")

	var decided atomic.Bool

	rec := newRecorder()
	one := rec.step("one", func(_ context.Context, sc durable.StepContext) ([]byte, error) {
		if _, ok := sc.Operation.Step("decision"); ok {
			decided.Store(true)
		}

		return nil, nil
	})
	stop := runInBackground(t, newTestRunner(t, store, "a", one, durable.RecordOnly("decision")))

	got := waitFor(t, store, plain.ID, "succeeded", inState(durable.StateSucceeded))
	if _, ok := got.Step("decision"); ok || decided.Load() {
		t.Fatalf("operation = %+v, want no record of the decision", got)
	}

	stop()

	op := start(t, store, "decided")

	old, err := store.Claim(t.Context(), durable.ClaimRequest{
		Owner: "old", Kinds: []durable.Kind{testKind}, MaxVersions: nil, Lease: testLease,
		TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	if err := store.RecordStep(t.Context(), old.Claim.Step("decision"), nil); err != nil {
		t.Fatalf("RecordStep: %v", err)
	}

	runInBackground(t, newTestRunner(t, store, "b", one, durable.RecordOnly("decision")))
	waitFor(t, store, op.ID, "succeeded", inState(durable.StateSucceeded))

	if !decided.Load() || rec.count("one") != 2 {
		t.Fatalf("decision read = %t, runs = %d; want the step to run and to read the decision",
			decided.Load(), rec.count("one"))
	}
}

// TestRunnerEndsARecordedFailure proves that an operation whose failed end
// committed with a lost answer runs no step again and ends failed, also when
// every step of its kind is recorded.
func TestRunnerEndsARecordedFailure(t *testing.T) {
	t.Parallel()

	for name, steps := range map[string][]string{
		"open step": {durable.StepFailed}, "recorded step": {"one", durable.StepFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			endWithLostAnswer(t, steps)
		})
	}
}

// endWithLostAnswer runs an operation whose step records steps and then gets no
// answer, and checks the end of the next claim.
func endWithLostAnswer(t *testing.T, steps []string) {
	t.Helper()

	store := durabletest.NewMem().Store()
	rec := newRecorder()
	r := newTestRunner(
		t,
		store,
		"a",
		rec.step("one", func(ctx context.Context, sc durable.StepContext) ([]byte, error) {
			for _, name := range steps {
				if err := store.RecordStep(ctx, sc.Operation.Claim.Step(name), nil); err != nil {
					return nil, err
				}
			}

			return nil, gapError()
		}),
	)

	op := start(t, store, "k")

	if err := r.RunOnce(t.Context()); !errors.Is(err, durable.ErrDeferred) {
		t.Fatalf("first run = %v, want ErrDeferred", err)
	}

	if err := r.RunOnce(t.Context()); err != nil {
		t.Fatalf("second run: %v", err)
	}

	got := mustGet(t, store, op.ID)
	if got.State != durable.StateFailed || !strings.Contains(got.LastError, durable.ErrFailureRecorded.Error()) ||
		rec.count("one") != 1 {
		t.Fatalf("operation = %+v after %d steps, want failed with %v after 1", got, rec.count("one"),
			durable.ErrFailureRecorded)
	}
}

func TestRunnerStopsAtCancel(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	rec := newRecorder()
	started := make(chan struct{})

	op := start(t, store, "k")
	runInBackground(t, newTestRunner(t, store, "a", blockUntilDone("one", started), rec.step("two", nil)))

	<-started

	if err := store.Cancel(t.Context(), op.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	got := waitFor(t, store, op.ID, "canceled", inState(durable.StateCanceled))
	if len(got.Steps) != 0 || rec.count("two") != 0 {
		t.Fatalf("operation after cancel = %+v, two ran %d times; want no step", got, rec.count("two"))
	}
}

func TestRunnerEndsCanceledWhenAStepWriteIsRefused(t *testing.T) {
	t.Parallel()

	mem := durabletest.NewMem()
	store := newCountingStore(mem.Store())
	domain := mem.Harness().Domain

	ns, err := domain.CreateNamespace(t.Context(), "ns")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	write := durable.Step{Name: "one", Run: func(ctx context.Context, sc durable.StepContext) ([]byte, error) {
		if err := store.Cancel(ctx, sc.Operation.ID); err != nil {
			return nil, err
		}

		return nil, domain.WriteStep(ctx, sc.Fence, ns, "v", durabletest.Hooks{Before: nil, After: nil})
	}}

	op := start(t, store, "k")

	if err := newTestRunner(t, store, "a", write).RunOnce(t.Context()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	got := mustGet(t, store, op.ID)
	if got.State != durable.StateCanceled || got.Failures != 0 || store.fails.Load() != 0 || len(got.Steps) != 0 {
		t.Fatalf("operation = %+v, %d Fail calls; want canceled with no failure and no step", got,
			store.fails.Load())
	}
}

func TestRunnerReleasesWhenCompleteFindsACancel(t *testing.T) {
	t.Parallel()

	inner := durabletest.NewMem().Store()
	store := newCountingStore(inner)

	// A cancel arrives between the last step and Complete.
	store.complete = func(ctx context.Context, c durable.Claim) error {
		if err := inner.Cancel(ctx, c.Operation); err != nil {
			return err
		}

		return inner.Complete(ctx, c)
	}

	op := start(t, store, "k")

	if err := newTestRunner(t, store, "a", newRecorder().step("one", nil)).RunOnce(t.Context()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	if got := mustGet(t, store, op.ID); got.State != durable.StateCanceled || store.releases.Load() != 1 {
		t.Fatalf("operation = %+v after %d releases, want canceled by one release", got, store.releases.Load())
	}
}

func TestRunnerDoesNotFailWhenAStepWriteFindsTheClaimLost(t *testing.T) {
	t.Parallel()

	store := newCountingStore(durabletest.NewMem().Store())
	lost := newRecorder().step("one", func(context.Context, durable.StepContext) ([]byte, error) {
		return nil, fmt.Errorf("write state: %w", durable.ErrClaimLost)
	})

	op := start(t, store, "k")

	if err := newTestRunner(t, store, "a", lost).RunOnce(t.Context()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	if got := mustGet(t, store, op.ID); store.ends() != 0 || got.Failures != 0 {
		t.Fatalf("after a step write found the claim lost: %d end writes, operation %+v; want no write", store.ends(),
			got)
	}
}

func TestRunnerStopsWhenClaimLost(t *testing.T) {
	t.Parallel()

	store := newCountingStore(durabletest.NewMem().Store())
	store.extend = func(context.Context, durable.Claim, time.Duration) (durable.Claim, error) {
		return durable.Claim{Operation: "", Owner: "", Token: 0, ExpiresAt: time.Time{}}, durable.ErrClaimLost
	}

	rec := newRecorder()
	started := make(chan struct{})
	op := start(t, store, "k")

	err := newTestRunner(t, store, "a", blockUntilDone("one", started), rec.step("two", nil)).RunOnce(t.Context())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	if got := mustGet(t, store, op.ID); store.ends() != 0 || len(got.Steps) != 0 || rec.count("two") != 0 {
		t.Fatalf("after a lost claim: %d end writes, steps %+v, two ran %d times; want no write", store.ends(),
			got.Steps, rec.count("two"))
	}
}

func TestRunnerStopsAStepBeforeTheLeaseEndsWithNoRenewal(t *testing.T) {
	t.Parallel()

	inner := durabletest.NewMem().Store()
	store := newCountingStore(inner)
	store.extend = func(context.Context, durable.Claim, time.Duration) (durable.Claim, error) {
		return durable.Claim{Operation: "", Owner: "", Token: 0, ExpiresAt: time.Time{}}, errNetwork
	}

	stopped := make(chan time.Time, 1)
	step := durable.Step{Name: "one", Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
		<-ctx.Done()
		stopped <- time.Now()

		return nil, ctx.Err()
	}}

	op := start(t, store, "k")
	began := time.Now()

	// RunOnce answers ErrClaimLost, so that Run backs off before its next
	// claim.
	if err := newTestRunner(t, store, "a", step).RunOnce(t.Context()); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("RunOnce with no renewal: error = %v, want ErrClaimLost", err)
	}

	// The step must stop before the lease ends, so that a new holder never
	// runs it at the same time.
	if took := (<-stopped).Sub(began); took >= testLease {
		t.Fatalf("the step stopped %v after the claim, want before the end of the lease %v", took, testLease)
	}

	// The runner releases the claim while it is live, so the stop is no
	// expiry and no failure.
	got := mustGet(t, inner, op.ID)
	if store.releases.Load() != 1 || store.completes.Load()+store.fails.Load() != 0 ||
		got.State != durable.StatePending || got.Expiries != 0 || got.Failures != 0 {
		t.Fatalf("after a stop near the end of the lease: %d releases, operation %+v; want one release, pending, "+
			"no expiry and no failure", store.releases.Load(), got)
	}
}

func TestRunnerStopsAStepAtTheFirstFailedRenewal(t *testing.T) {
	t.Parallel()

	inner := durabletest.NewMem().Store()
	store := newCountingStore(inner)
	store.extend = func(context.Context, durable.Claim, time.Duration) (durable.Claim, error) {
		return durable.Claim{Operation: "", Owner: "", Token: 0, ExpiresAt: time.Time{}}, errNetwork
	}

	stopped := make(chan time.Time, 1)
	step := durable.Step{Name: "one", Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
		<-ctx.Done()
		stopped <- time.Now()

		return nil, ctx.Err()
	}}

	op := start(t, store, "k")
	cfg := testConfig(store, "a", step)
	cfg.StopOnRenewalError = true
	began := time.Now()

	if err := newRunner(t, cfg).RunOnce(t.Context()); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("RunOnce with a failed renewal: error = %v, want ErrClaimLost", err)
	}

	// The first renewal comes after testRenew. The step stops then, long
	// before the margin of the lease.
	if took := (<-stopped).Sub(began); took >= testLease/2 {
		t.Fatalf("the step stopped %v after the claim, want soon after the first renewal %v", took, testRenew)
	}

	got := mustGet(t, inner, op.ID)
	if store.releases.Load() != 1 || got.State != durable.StatePending || got.Expiries != 0 || got.Failures != 0 {
		t.Fatalf("after a stop at a failed renewal: %d releases, operation %+v; want one release, pending, "+
			"no expiry and no failure", store.releases.Load(), got)
	}
}

func TestRunnerKeepsAStepWithASlowRenewal(t *testing.T) {
	t.Parallel()

	inner := durabletest.NewMem().Store()
	store := newCountingStore(inner)

	// Each Extend takes longer than the renewal interval, and much less
	// than the lease.
	store.extend = func(ctx context.Context, c durable.Claim, lease time.Duration) (durable.Claim, error) {
		timer := time.NewTimer(testRenew + testRenew/2)
		defer timer.Stop()

		select {
		case <-ctx.Done():
			return durable.Claim{Operation: "", Owner: "", Token: 0, ExpiresAt: time.Time{}}, ctx.Err()
		case <-timer.C:
		}

		return inner.Extend(ctx, c, lease)
	}

	long := durable.Step{Name: "one", Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
		timer := time.NewTimer(2 * testLease)
		defer timer.Stop()

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, nil
		}
	}}

	op := start(t, store, "k")

	if err := newTestRunner(t, store, "a", long).RunOnce(t.Context()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	if got := mustGet(t, inner, op.ID); got.State != durable.StateSucceeded || got.Expiries != 0 {
		t.Fatalf("operation with slow renewals = %+v, want succeeded with no expiry", got)
	}
}

func TestOneHolderRunsAStepWhenOneRunnerCannotRenew(t *testing.T) {
	t.Parallel()

	inner := durabletest.NewMem().Store()
	broken := newCountingStore(inner)
	broken.extend = func(context.Context, durable.Claim, time.Duration) (durable.Claim, error) {
		return durable.Claim{Operation: "", Owner: "", Token: 0, ExpiresAt: time.Time{}}, errNetwork
	}

	var active, most atomic.Int32

	// The step runs longer than the lease, so the runner that cannot renew
	// never finishes it.
	long := durable.Step{Name: "one", Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
		now := active.Add(1)
		defer active.Add(-1)

		for {
			old := most.Load()
			if now <= old || most.CompareAndSwap(old, now) {
				break
			}
		}

		timer := time.NewTimer(testLease + testLease/2)
		defer timer.Stop()

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, nil
		}
	}}

	op := start(t, inner, "k")

	runInBackground(t, newTestRunner(t, broken, "a", long))
	runInBackground(t, newTestRunner(t, inner, "b", long))

	waitFor(t, inner, op.ID, "succeeded", inState(durable.StateSucceeded))

	if most.Load() > 1 {
		t.Fatalf("%d holders ran the step at one time, want at most 1", most.Load())
	}
}

func TestRunnerReleasesAtShutdown(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	started := make(chan struct{})

	op := start(t, store, "k")
	stop := runInBackground(t, newTestRunner(t, store, "a", blockUntilDone("one", started)))

	<-started
	stop()

	got := mustGet(t, store, op.ID)
	if got.State != durable.StatePending || got.Claim.Token != 0 || got.Attempt != 1 || got.Failures != 0 {
		t.Fatalf("operation after shutdown = %+v, want pending with no claim and no failure", got)
	}
}

// failingClaims answers the first n claims with a network error.
type failingClaims struct {
	durable.Store

	n     atomic.Int32
	times chan time.Time
}

func (s *failingClaims) Claim(ctx context.Context, req durable.ClaimRequest) (durable.Operation, error) {
	if s.n.Add(-1) >= 0 {
		s.times <- time.Now()

		return durable.Operation{}, errNetwork
	}

	return s.Store.Claim(ctx, req)
}

func TestRunnerBacksOffAfterClaimErrors(t *testing.T) {
	t.Parallel()

	const failures = 4

	store := &failingClaims{
		Store: durabletest.NewMem().Store(),
		n:     atomic.Int32{},
		times: make(chan time.Time, failures),
	}
	store.n.Store(failures)

	cfg := testConfig(store, "a", newRecorder().step("one", nil))
	cfg.ClaimBackoff = durable.Backoff{Base: 40 * time.Millisecond, Max: 400 * time.Millisecond}
	cfg.Rand = func() float64 { return 0.999 }

	runInBackground(t, newRunner(t, cfg))

	at := make([]time.Time, 0, failures)
	for range failures {
		at = append(at, <-store.times)
	}

	// The delays before jitter are 40, 80 and 160 ms, and the jitter source
	// keeps them close to that.
	if gap := at[3].Sub(at[2]); gap < 120*time.Millisecond {
		t.Fatalf("delay after the third claim error = %v, want about 160 ms", gap)
	}
}

func TestTwoRunnersRunEachStepOnce(t *testing.T) {
	t.Parallel()

	store := durabletest.NewMem().Store()
	rec := newRecorder()
	steps := []durable.Step{rec.step("one", nil), rec.step("two", nil)}

	const ops = 6

	ids := make([]durable.ID, 0, ops)
	for i := range ops {
		ids = append(ids, start(t, store, fmt.Sprintf("k%d", i)).ID)
	}

	runInBackground(t, newTestRunner(t, store, "a", steps...))
	runInBackground(t, newTestRunner(t, store, "b", steps...))

	for _, id := range ids {
		waitFor(t, store, id, "succeeded", inState(durable.StateSucceeded))
	}

	if rec.count("one") != ops || rec.count("two") != ops {
		t.Fatalf("runs: one %d, two %d; want %d each", rec.count("one"), rec.count("two"), ops)
	}
}

func stepNames(op durable.Operation) []string {
	names := make([]string, 0, len(op.Steps))
	for _, s := range op.Steps {
		names = append(names, s.Name)
	}

	return names
}

// staleReleaseStore answers each Release with ErrClaimLost, as a store does
// for a claim that another instance took, and keeps the claim it received.
type staleReleaseStore struct {
	durable.Store

	released chan durable.Claim
}

func (s *staleReleaseStore) Release(_ context.Context, c durable.Claim) error {
	s.released <- c

	return durable.ErrClaimLost
}

// TestRunnerReleaseAtStopCarriesTheClaimToken proves the fence at a stop: the
// runner releases with the claim that it holds, token included, so the store
// refuses the release of a claim that another instance took. The refusal is
// not an error of the runner and starts no other write.
func TestRunnerReleaseAtStopCarriesTheClaimToken(t *testing.T) {
	t.Parallel()

	store := &staleReleaseStore{Store: durabletest.NewMem().Store(), released: make(chan durable.Claim, 1)}
	started := make(chan struct{})
	op := start(t, store, "k")

	stop := runInBackground(t, newTestRunner(t, store, "a", blockUntilDone("two", started)))

	<-started
	stop()

	held := mustGet(t, store.Store, op.ID).Claim
	if held.Token == 0 {
		t.Fatalf("operation has no claim after a refused release: %+v", held)
	}

	select {
	case got := <-store.released:
		if got.Token != held.Token || got.Owner != "a" {
			t.Fatalf("release carried claim %+v, want the live claim %+v", got, held)
		}
	default:
		t.Fatal("the runner did not release at the stop")
	}
}

// failingExtend is an Extend that never succeeds, as when the store is down.
func failingExtend(context.Context, durable.Claim, time.Duration) (durable.Claim, error) {
	return durable.Claim{Operation: "", Owner: "", Token: 0, ExpiresAt: time.Time{}}, errNetwork
}

// blockStep is a step that runs until its context ends.
func blockStep(ran *atomic.Int32) durable.Step {
	return durable.Step{Name: "one", Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
		ran.Add(1)
		<-ctx.Done()

		return nil, ctx.Err()
	}}
}

func TestRunnerEndsAnOperationAfterTooManyDeadlineReleases(t *testing.T) {
	t.Parallel()

	const limit = 2

	inner := durabletest.NewMem().Store()
	store := newCountingStore(inner)
	store.extend = failingExtend

	var ran atomic.Int32

	cfg := testConfig(store, "a", blockStep(&ran))
	cfg.DeadlineReleaseLimit = limit
	runner := newRunner(t, cfg)
	op := start(t, store, "k")

	for round := 1; round <= limit; round++ {
		if err := runner.RunOnce(t.Context()); !errors.Is(err, durable.ErrClaimLost) {
			t.Fatalf("round %d: RunOnce error = %v, want ErrClaimLost", round, err)
		}

		if got := mustGet(t, inner, op.ID); got.State != durable.StatePending || got.DeadlineReleases != round ||
			got.Failures != 0 || got.Expiries != 0 {
			t.Fatalf("round %d: operation = %+v, want pending with %d deadline releases", round, got, round)
		}
	}

	// The next claim reaches the limit: the runner ends the operation before
	// any step.
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("RunOnce at the limit: %v", err)
	}

	got := mustGet(t, inner, op.ID)
	if got.State != durable.StateFailed || ran.Load() != limit ||
		!strings.Contains(got.LastError, durable.ErrDeadlineReleaseLimit.Error()) {
		t.Fatalf("operation at the limit = %+v, step ran %d times; want failed with the cause %q and %d runs",
			got, ran.Load(), durable.ErrDeadlineReleaseLimit, limit)
	}
}

func TestRunnerResetsTheDeadlineReleasesAfterAnEndWrite(t *testing.T) {
	t.Parallel()

	const limit = 2

	inner := durabletest.NewMem().Store()
	store := newCountingStore(inner)
	store.extend = failingExtend

	var ran atomic.Int32

	cfg := testConfig(store, "a", blockStep(&ran))
	cfg.DeadlineReleaseLimit = limit
	op := start(t, store, "k")

	// Round 1: no renewal succeeds, so the count is 1.
	if err := newRunner(t, cfg).RunOnce(t.Context()); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("RunOnce without renewal: error = %v, want ErrClaimLost", err)
	}

	runRenewedAndDeferred(t, inner, store, op.ID, limit)

	// Round 3: no renewal again. The count is 1, below the limit, so the
	// operation stays pending and the step runs.
	store.extend = failingExtend

	if err := newRunner(t, cfg).RunOnce(t.Context()); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("RunOnce without renewal: error = %v, want ErrClaimLost", err)
	}

	if got := mustGet(t, inner, op.ID); got.State != durable.StatePending || got.DeadlineReleases != 1 {
		t.Fatalf("operation after the second stop = %+v, want pending with 1 deadline release", got)
	}
}

// claimAndReleaseAtDeadline raises the count of deadline releases of the
// pending operation by 1 through the store.
func claimAndReleaseAtDeadline(t *testing.T, store durable.Store) {
	t.Helper()

	held, err := store.Claim(t.Context(), durable.ClaimRequest{
		Owner: "a", Kinds: []durable.Kind{testKind}, MaxVersions: nil, Lease: time.Minute, TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	if err := store.ReleaseAtDeadline(t.Context(), held.Claim); err != nil {
		t.Fatalf("ReleaseAtDeadline: %v", err)
	}
}

func TestRunnerDefaultsTheDeadlineReleaseLimit(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		count     int
		wantState durable.State
		wantRuns  int32
	}{
		{"at the default limit", durable.DefaultDeadlineReleaseLimit, durable.StateFailed, 0},
		{"one below the default limit", durable.DefaultDeadlineReleaseLimit - 1, durable.StateSucceeded, 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			inner := durabletest.NewMem().Store()
			op := start(t, inner, "k")

			for range tc.count {
				claimAndReleaseAtDeadline(t, inner)
			}

			var ran atomic.Int32

			step := durable.Step{Name: "one", Run: func(context.Context, durable.StepContext) ([]byte, error) {
				ran.Add(1)

				return nil, nil
			}}

			// A step that ignores its context would hang the test until the
			// timeout of the package, so the run has its own timeout.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()

			// DeadlineReleaseLimit 0 takes the default.
			if err := newRunner(t, testConfig(inner, "a", step)).RunOnce(ctx); err != nil {
				t.Fatalf("RunOnce: %v", err)
			}

			if got := mustGet(t, inner, op.ID); got.State != tc.wantState || ran.Load() != tc.wantRuns {
				t.Fatalf("operation with %d deadline releases = %+v, step ran %d times; want state %s and %d runs",
					tc.count, got, ran.Load(), tc.wantState, tc.wantRuns)
			}
		})
	}
}

// blockingExtend returns an Extend that calls before, then blocks until its
// context ends and returns the error of the context.
func blockingExtend(
	before func(context.Context, durable.Claim, time.Duration) error,
) func(context.Context, durable.Claim, time.Duration) (durable.Claim, error) {
	return func(ctx context.Context, c durable.Claim, lease time.Duration) (durable.Claim, error) {
		if err := before(ctx, c, lease); err != nil {
			return c, err
		}

		<-ctx.Done()

		return durable.Claim{}, ctx.Err()
	}
}

// runUntilLimit runs runner for limit rounds, each of which must end with
// ErrClaimLost and one more deadline release, and then once more, to reach the
// limit.
func runUntilLimit(t *testing.T, runner *durable.Runner, inner durable.Store, id durable.ID, limit int) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	for round := 1; round <= limit; round++ {
		if err := runner.RunOnce(ctx); !errors.Is(err, durable.ErrClaimLost) {
			t.Fatalf("round %d: RunOnce error = %v, want ErrClaimLost", round, err)
		}

		if got := mustGet(t, inner, id); got.State != durable.StatePending || got.DeadlineReleases != round {
			t.Fatalf("round %d: operation = %+v, want pending with %d deadline releases", round, got, round)
		}
	}

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce at the limit: %v", err)
	}
}

// TestRunnerEndsAfterRenewalsThatBlockPastTheirTimeout proves that an Extend
// whose reply comes after its timeout does not hide a holder that keeps
// losing the lease: the operation ends failed with ErrDeadlineReleaseLimit,
// whether or not the late Extend committed.
func TestRunnerEndsAfterRenewalsThatBlockPastTheirTimeout(t *testing.T) {
	t.Parallel()

	inner := func(store durable.Store) func(context.Context, durable.Claim, time.Duration) error {
		return func(ctx context.Context, c durable.Claim, lease time.Duration) error {
			_, err := store.Extend(context.WithoutCancel(ctx), c, lease)

			return err
		}
	}
	nothing := func(context.Context, durable.Claim, time.Duration) error { return nil }

	for _, tc := range []struct {
		name   string
		before func(durable.Store) func(context.Context, durable.Claim, time.Duration) error
	}{
		{"the late Extend commits", inner},
		{"the late Extend does not commit", func(durable.Store) func(context.Context, durable.Claim, time.Duration) error {
			return nothing
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			const limit = 2

			inner := durabletest.NewMem().Store()
			store := newCountingStore(inner)
			store.extend = blockingExtend(tc.before(inner))

			var ran atomic.Int32

			cfg := testConfig(store, "a", blockStep(&ran))
			cfg.DeadlineReleaseLimit = limit
			op := start(t, store, "k")

			runUntilLimit(t, newRunner(t, cfg), inner, op.ID, limit)

			got := mustGet(t, inner, op.ID)
			if got.State != durable.StateFailed ||
				!strings.Contains(got.LastError, durable.ErrDeadlineReleaseLimit.Error()) {
				t.Fatalf("operation at the limit = %+v; want failed with the cause %q",
					got, durable.ErrDeadlineReleaseLimit)
			}
		})
	}
}

// TestRunnerDoesNotCountADatabaseGap proves that a renewal that fails
// because the database cannot be reached leaves the count of deadline
// releases at 0, so a gap longer than the limit does not fail the operation.
func TestRunnerDoesNotCountADatabaseGap(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		err      error
		deferred func(error) bool
	}{
		{"namespace.ErrUnreachable", fmt.Errorf("extend: %w", namespace.ErrUnreachable), nil},
		{"the Deferred function matches", errGap, func(err error) bool { return errors.Is(err, errGap) }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			const limit = 2

			inner := durabletest.NewMem().Store()
			store := newCountingStore(inner)
			store.extend = func(context.Context, durable.Claim, time.Duration) (durable.Claim, error) {
				return durable.Claim{}, tc.err
			}

			var ran atomic.Int32

			cfg := testConfig(store, "a", blockStep(&ran))
			cfg.DeadlineReleaseLimit = limit
			cfg.Deferred = tc.deferred
			runner := newRunner(t, cfg)
			op := start(t, store, "k")

			// One round more than the limit: a counted release would fail
			// the operation at the last claim.
			for round := 1; round <= limit+1; round++ {
				if err := runner.RunOnce(t.Context()); !errors.Is(err, durable.ErrClaimLost) {
					t.Fatalf("round %d: RunOnce error = %v, want ErrClaimLost", round, err)
				}

				if got := mustGet(t, inner, op.ID); got.State != durable.StatePending || got.DeadlineReleases != 0 ||
					got.Failures != 0 {
					t.Fatalf("round %d: operation = %+v, want pending with 0 deadline releases", round, got)
				}
			}
		})
	}
}

// TestRunnerCountsAfterAGapThatARenewalFollows proves that the count of
// deadline releases grows when a gap is followed by a renewal that succeeds,
// and then by renewals that fail for a reason that is not a gap. The release
// at the deadline counts.
func TestRunnerCountsAfterAGapThatARenewalFollows(t *testing.T) {
	t.Parallel()

	inner := durabletest.NewMem().Store()
	store := newCountingStore(inner)

	var calls atomic.Int32

	store.extend = func(ctx context.Context, c durable.Claim, lease time.Duration) (durable.Claim, error) {
		switch calls.Add(1) {
		case 1:
			return durable.Claim{}, fmt.Errorf("extend: %w", namespace.ErrUnreachable)
		case 2:
			return inner.Extend(ctx, c, lease)
		default:
			return durable.Claim{}, errNetwork
		}
	}

	var ran atomic.Int32

	cfg := testConfig(store, "a", blockStep(&ran))
	cfg.DeadlineReleaseLimit = 2
	op := start(t, store, "k")

	if err := newRunner(t, cfg).RunOnce(t.Context()); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("RunOnce: error = %v, want ErrClaimLost", err)
	}

	if calls.Load() < 3 {
		t.Fatalf("Extend calls = %d, want at least 3", calls.Load())
	}

	if got := mustGet(t, inner, op.ID); got.State != durable.StatePending || got.DeadlineReleases != 1 {
		t.Fatalf("operation = %+v, want pending with 1 deadline release", got)
	}
}

// runRenewedAndDeferred runs one attempt in which a renewal succeeds, and the
// step then asks for a wait, so the runner releases with no failure. It
// checks that the count of deadline releases is 0 after it.
func runRenewedAndDeferred(t *testing.T, inner durable.Store, store *countingStore, id durable.ID, limit int) {
	t.Helper()

	// runner releases with no failure.
	renewed := make(chan struct{})
	store.extend = func(ctx context.Context, c durable.Claim, lease time.Duration) (durable.Claim, error) {
		extended, err := inner.Extend(ctx, c, lease)
		if err == nil {
			select {
			case <-renewed:
			default:
				close(renewed)
			}
		}

		return extended, err
	}

	cfg2 := testConfig(
		store,
		"a",
		durable.Step{Name: "one", Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
			select {
			case <-renewed:
				return nil, errPaused
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}},
	)
	cfg2.DeadlineReleaseLimit = limit
	cfg2.Deferred = func(err error) bool { return errors.Is(err, errPaused) }

	if err := newRunner(t, cfg2).RunOnce(t.Context()); !errors.Is(err, durable.ErrDeferred) {
		t.Fatalf("RunOnce with a renewal: error = %v, want ErrDeferred", err)
	}

	if got := mustGet(t, inner, id); got.DeadlineReleases != 0 || got.State != durable.StatePending {
		t.Fatalf("operation after a renewal = %+v, want pending with 0 deadline releases", got)
	}
}
