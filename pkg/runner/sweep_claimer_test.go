package runner_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

var errTestStore = errors.New("store failed")

// scopeAnswer is one answer of fakeScopes.Scope.
type scopeAnswer struct {
	pool  runner.Pool
	fence namespace.Fence
}

// fakeScopes answers Scope from a list, one answer for each call, and keeps the
// last answer for the later calls. scopeErr and fenceErr are what Scope and
// Fence return when they are not nil.
type fakeScopes struct {
	answers  []scopeAnswer
	calls    int
	current  namespace.Fence
	scopeErr error
	fenceErr error
}

func newScopes(current namespace.Fence, answers ...scopeAnswer) *fakeScopes {
	return &fakeScopes{answers: answers, calls: 0, current: current, scopeErr: nil, fenceErr: nil}
}

func (f *fakeScopes) Scope(_ context.Context, _ durable.Kind) (runner.Pool, namespace.Fence, error) {
	f.calls++

	if f.scopeErr != nil {
		return runner.Pool{}, namespace.Fence{}, f.scopeErr
	}

	i := min(f.calls-1, len(f.answers)-1)

	return f.answers[i].pool, f.answers[i].fence, nil
}

func (f *fakeScopes) Fence(_ context.Context, _ namespace.Name) (namespace.Fence, error) {
	if f.fenceErr != nil {
		return namespace.Fence{}, f.fenceErr
	}

	return f.current, nil
}

type fakeOperations struct {
	claims   int
	extends  int
	released int
	op       durable.Operation
	// pool and fence are the arguments of the last ClaimSweep.
	pool  string
	fence namespace.Fence
	// claimErr, extendErr and releaseErr are what ClaimSweep, Extend and
	// Release return. A ClaimSweep with an error claims nothing.
	claimErr   error
	extendErr  error
	releaseErr error
	// getErr is what Get returns when it is not nil.
	getErr error
}

func newOperations() *fakeOperations {
	var op durable.Operation

	op.ID, op.Key, op.Claim = "op-1", "sweep-key", testClaim()

	return &fakeOperations{
		claims: 0, extends: 0, released: 0, op: op, pool: "", fence: namespace.Fence{Namespace: "", FailoverVersion: 0},
		claimErr: nil, extendErr: nil, releaseErr: nil, getErr: nil,
	}
}

func (f *fakeOperations) ClaimSweep(
	_ context.Context, pool string, _ durable.ClaimRequest, fence namespace.Fence,
) (durable.Operation, error) {
	f.pool, f.fence = pool, fence

	if f.claimErr != nil {
		return durable.Operation{}, f.claimErr
	}

	f.claims++

	return f.op, nil
}

func (f *fakeOperations) Extend(_ context.Context, c durable.Claim, _ time.Duration) (durable.Claim, error) {
	f.extends++

	return c, f.extendErr
}

func (f *fakeOperations) Release(_ context.Context, _ durable.Claim) error {
	f.released++

	return f.releaseErr
}

func (f *fakeOperations) Get(_ context.Context, id durable.ID) (durable.Operation, error) {
	if f.getErr != nil {
		return durable.Operation{}, f.getErr
	}

	if id != f.op.ID {
		return durable.Operation{}, durable.ErrNotFound
	}

	return f.op, nil
}

// fakeStates is a fake SweepStateStore: it records the calls and returns the
// errors that the test sets.
type fakeStates struct {
	claimed    int
	released   int
	claimErr   error
	releaseErr error
}

// newStates returns a state store that answers MarkClaimed with claimErr and
// MarkReleased with releaseErr.
func newStates(claimErr, releaseErr error) *fakeStates {
	return &fakeStates{claimed: 0, released: 0, claimErr: claimErr, releaseErr: releaseErr}
}

func (f *fakeStates) MarkClaimed(
	_ context.Context, _ string, _ durable.Claim, _ namespace.Fence,
) error {
	f.claimed++

	return f.claimErr
}

func (f *fakeStates) MarkReleased(
	_ context.Context, _ string, _ durable.Claim, _ namespace.Fence,
) error {
	f.released++

	return f.releaseErr
}

type fakeReports struct {
	calls int
	err   error
}

func (f *fakeReports) StoreSweepReport(
	_ context.Context, _ durable.Claim, _ namespace.Fence, _ io.Reader,
) error {
	f.calls++

	return f.err
}

func testClaim() durable.Claim {
	var c durable.Claim

	c.Operation, c.Owner, c.Token = "op-1", "runner-1", 7

	return c
}

func testFence(version int64) namespace.Fence {
	return namespace.Fence{Namespace: "team", FailoverVersion: version}
}

func poolOf(id string, purpose runner.Purpose) runner.Pool {
	var p runner.Pool

	p.ID, p.Purpose = id, purpose

	return p
}

func sweepsPool(id string) runner.Pool { return poolOf(id, runner.PurposeSweeps) }

func jobsPool(id string) runner.Pool { return poolOf(id, runner.PurposeJobs) }

// claimRequest returns a valid request for the kinds, and change edits it.
func claimRequest(change func(r *durable.ClaimRequest), kinds ...durable.Kind) durable.ClaimRequest {
	r := durable.ClaimRequest{
		Owner: "runner-1", Kinds: kinds, MaxVersions: nil, Lease: time.Minute, TakeCanceled: false,
	}

	if change != nil {
		change(&r)
	}

	return r
}

// claimCase is one case of TestSweepClaimer.
type claimCase struct {
	name    string
	req     durable.ClaimRequest
	answers []scopeAnswer
	// wantErr is the error of the claim, or nil for a claim that works.
	wantErr error
	// wantClaims and wantFreed are the claims and the releases that the
	// operation store sees.
	wantClaims int
	wantFreed  int
	// denied is true when the refusal wraps ErrSweepClaimDenied, so the poll
	// handler writes the record of the refusal.
	denied bool
}

// claimed is the case of a claim that works.
func claimed(name string, req durable.ClaimRequest, answers ...scopeAnswer) claimCase {
	return claimCase{name: name, req: req, answers: answers, wantErr: nil, wantClaims: 1, wantFreed: 0, denied: false}
}

// refused is the case of a claim that the claimer refuses before it takes a
// claim. The refusal wraps ErrSweepClaimDenied, so the poll handler writes the
// record of the refusal and answers no work.
func refused(name string, req durable.ClaimRequest, answers ...scopeAnswer) claimCase {
	return claimCase{
		name: name, req: req, answers: answers, wantErr: runner.ErrInvalid,
		wantClaims: 0, wantFreed: 0, denied: true,
	}
}

// defect is the case of a claim request that the claimer refuses before it
// takes a claim without the sentinel of a refusal: the poll of the server
// built the owner and the lease, so an invalid one is a defect of the server
// and not a refusal that the handler records.
func defect(name string, req durable.ClaimRequest, answers ...scopeAnswer) claimCase {
	return claimCase{
		name: name, req: req, answers: answers, wantErr: runner.ErrInvalid,
		wantClaims: 0, wantFreed: 0, denied: false,
	}
}

// released is the case of a claim that the claimer takes back after a change of
// the pool.
func released(name string, wantErr error, req durable.ClaimRequest, answers ...scopeAnswer) claimCase {
	return claimCase{
		name: name, req: req, answers: answers, wantErr: wantErr, wantClaims: 1, wantFreed: 1, denied: false,
	}
}

// checkClaimResult checks the answer of Claim: the claim of the operation for
// no error, and an error that wraps wantErr, with no claim, otherwise. A
// refusal before the claim wraps ErrSweepClaimDenied, and a claim that the
// claimer took and released wraps ErrSweepClaimRefused.
func checkClaimResult(t *testing.T, got runner.SweepClaim, err error, tc *claimCase, fence namespace.Fence) {
	t.Helper()

	wantErr, wasReleased := tc.wantErr, tc.wantFreed > 0

	if wantErr == nil {
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}

		if got.Work.Sweep != "sweep-key" || got.Fence != fence || got.Claim.Token != 7 {
			t.Fatalf("Claim = %+v, want the sweep key, the fence and the claim of the operation", got)
		}

		return
	}

	if !errors.Is(err, wantErr) {
		t.Fatalf("Claim error = %v, want %v", err, wantErr)
	}

	// A claim that the claimer took and released says so, so that the poll
	// handler writes the record of the release. A refusal before any claim
	// names the denial sentinel instead, and a defect of the server names
	// neither.
	if isRefused := errors.Is(err, runner.ErrSweepClaimRefused); isRefused != wasReleased {
		t.Fatalf("Claim error = %v, ErrSweepClaimRefused = %t, want %t", err, isRefused, wasReleased)
	}

	// A claim that the claimer released also wraps durable.ErrNoWork, so the
	// poll answers 204. Any other refusal here keeps its own answer.
	if wasReleased && !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("Claim error = %v, want it to wrap durable.ErrNoWork after a release", err)
	}

	if isDenied := errors.Is(err, runner.ErrSweepClaimDenied); isDenied != tc.denied {
		t.Fatalf("Claim error = %v, ErrSweepClaimDenied = %t, want %t", err, isDenied, tc.denied)
	}

	if got.Claim.Token != 0 {
		t.Fatalf("Claim returned the claim %+v with an error", got.Claim)
	}
}

func claimCases() []claimCase {
	fence := testFence(3)
	kind := runner.SweepKind("rp-1")
	ok := scopeAnswer{pool: sweepsPool("rp-1"), fence: fence}

	return []claimCase{
		claimed("sweep pool claims a sweep operation", claimRequest(nil, kind), ok),
		refused("jobs pool gets no work", claimRequest(nil, kind), scopeAnswer{pool: jobsPool("rp-1"), fence: fence}),
		refused("kind of a job gets no work", claimRequest(nil, "job.rp-1"), ok),
		// Without the sweep prefix check, the kind "rp-1" would name the pool
		// "rp-1" and claim its sweep.
		refused("kind with no sweep prefix gets no work", claimRequest(nil, "rp-1"), ok),
		refused("kind of another pool gets no work", claimRequest(nil, kind),
			scopeAnswer{pool: sweepsPool("rp-2"), fence: fence}),
		refused("kinds of two pools get no work", claimRequest(nil, kind, runner.SweepKind("rp-2")), ok),
		refused("no kind gets no work", claimRequest(nil), ok),
		defect("no owner gets no work", claimRequest(func(r *durable.ClaimRequest) { r.Owner = "" }, kind), ok),
		defect("lease that is not positive gets no work",
			claimRequest(func(r *durable.ClaimRequest) { r.Lease = 0 }, kind), ok),
		released("purpose change during the claim releases the claim", runner.ErrInvalid, claimRequest(nil, kind), ok,
			scopeAnswer{pool: jobsPool("rp-1"), fence: fence}),
		released("fence change during the claim releases the claim", namespace.ErrFenced, claimRequest(nil, kind), ok,
			scopeAnswer{pool: sweepsPool("rp-1"), fence: testFence(4)}),
	}
}

// TestSweepClaimer proves the rules of the claimer of the sweeps: it takes a
// sweep kind of a sweep pool, and it refuses a pool that does not run sweeps,
// without a claim, or with its release when the pool changes during the claim.
func TestSweepClaimer(t *testing.T) {
	t.Parallel()

	fence := testFence(3)

	for _, tc := range claimCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ops := newOperations()

			c, err := runner.NewSweepClaimer(
				ops, newScopes(fence, tc.answers...), &fakeReports{calls: 0, err: nil}, newStates(nil, nil),
			)
			if err != nil {
				t.Fatalf("NewSweepClaimer: %v", err)
			}

			got, err := c.Claim(t.Context(), tc.req)

			checkClaimResult(t, got, err, &tc, fence)

			if ops.claims != tc.wantClaims || ops.released != tc.wantFreed {
				t.Fatalf("claims = %d, releases = %d, want %d and %d", ops.claims, ops.released, tc.wantClaims,
					tc.wantFreed)
			}
		})
	}
}

// TestSweepClaimerFence proves that a write under a stale fence reaches no
// port, and that a report store error and a claim lost error reach the caller.
func TestSweepClaimerFence(t *testing.T) {
	t.Parallel()

	fence, stale, claim := testFence(3), testFence(2), testClaim()

	newClaimer := func(t *testing.T, reports *fakeReports) (runner.SweepClaimer, *fakeOperations) {
		t.Helper()

		ops := newOperations()
		scopes := newScopes(fence, scopeAnswer{pool: sweepsPool("rp-1"), fence: fence})

		c, err := runner.NewSweepClaimer(ops, scopes, reports, newStates(nil, nil))
		if err != nil {
			t.Fatalf("NewSweepClaimer: %v", err)
		}

		return c, ops
	}

	t.Run("report under a stale fence stores nothing", func(t *testing.T) {
		t.Parallel()

		reports := &fakeReports{calls: 0, err: nil}
		c, _ := newClaimer(t, reports)

		err := c.Report(t.Context(), claim, stale, strings.NewReader("x"))
		if !errors.Is(err, namespace.ErrFenced) || reports.calls != 0 {
			t.Fatalf("Report = %v with %d store calls, want ErrFenced and 0", err, reports.calls)
		}
	})

	t.Run("release under a stale fence releases nothing", func(t *testing.T) {
		t.Parallel()

		c, ops := newClaimer(t, &fakeReports{calls: 0, err: nil})

		err := c.Release(t.Context(), claim, stale)
		if !errors.Is(err, namespace.ErrFenced) || ops.released != 0 {
			t.Fatalf("Release = %v with %d releases, want ErrFenced and 0", err, ops.released)
		}
	})

	t.Run("renew under a stale fence renews nothing", func(t *testing.T) {
		t.Parallel()

		c, _ := newClaimer(t, &fakeReports{calls: 0, err: nil})

		_, err := c.Renew(t.Context(), claim, stale, time.Minute)
		if !errors.Is(err, namespace.ErrFenced) {
			t.Fatalf("Renew = %v, want ErrFenced", err)
		}
	})

	t.Run("report maps a lost claim", func(t *testing.T) {
		t.Parallel()

		c, _ := newClaimer(t, &fakeReports{calls: 0, err: durable.ErrClaimLost})

		err := c.Report(t.Context(), claim, fence, strings.NewReader("x"))
		if !errors.Is(err, runner.ErrClaimLost) {
			t.Fatalf("Report = %v, want ErrClaimLost", err)
		}
	})

	t.Run("report keeps another store error", func(t *testing.T) {
		t.Parallel()

		c, _ := newClaimer(t, &fakeReports{calls: 0, err: errTestStore})

		err := c.Report(t.Context(), claim, fence, strings.NewReader("x"))
		if !errors.Is(err, errTestStore) {
			t.Fatalf("Report = %v, want the store error", err)
		}
	})
}

// TestSweepClaimerFenceReadFails proves that a fence read that fails refuses
// the report, the release and the renewal, and that each of them changes
// nothing.
func TestSweepClaimerFenceReadFails(t *testing.T) {
	t.Parallel()

	fence, claim := testFence(3), testClaim()

	ops := newOperations()
	reports := &fakeReports{calls: 0, err: nil}
	states := newStates(nil, nil)
	scopes := newScopes(fence, scopeAnswer{pool: sweepsPool("rp-1"), fence: fence})
	scopes.fenceErr = errTestStore

	c, err := runner.NewSweepClaimer(ops, scopes, reports, states)
	if err != nil {
		t.Fatalf("NewSweepClaimer: %v", err)
	}

	if err := c.Report(t.Context(), claim, fence, strings.NewReader("x")); !errors.Is(err, errTestStore) ||
		reports.calls != 0 {
		t.Fatalf("Report = %v with %d store calls, want the fence error and 0", err, reports.calls)
	}

	if err := c.Release(t.Context(), claim, fence); !errors.Is(err, errTestStore) ||
		ops.released != 0 || states.released != 0 {
		t.Fatalf("Release = %v with %d releases and %d state moves, want the fence error, 0 and 0",
			err, ops.released, states.released)
	}

	if _, err := c.Renew(t.Context(), claim, fence, time.Minute); !errors.Is(err, errTestStore) || ops.extends != 0 {
		t.Fatalf("Renew = %v with %d extensions, want the fence error and 0", err, ops.extends)
	}
}

// TestSweepClaimerLostClaim proves that Renew and Release map the lost claim of
// the operation store to ErrClaimLost, so the runner protocol answers 409.
func TestSweepClaimerLostClaim(t *testing.T) {
	t.Parallel()

	fence, claim := testFence(3), testClaim()

	newClaimer := func(t *testing.T, ops *fakeOperations) runner.SweepClaimer {
		t.Helper()

		scopes := newScopes(fence, scopeAnswer{pool: sweepsPool("rp-1"), fence: fence})

		c, err := runner.NewSweepClaimer(ops, scopes, &fakeReports{calls: 0, err: nil}, newStates(nil, nil))
		if err != nil {
			t.Fatalf("NewSweepClaimer: %v", err)
		}

		return c
	}

	t.Run("renew", func(t *testing.T) {
		t.Parallel()

		ops := newOperations()
		ops.extendErr = durable.ErrClaimLost

		_, err := newClaimer(t, ops).Renew(t.Context(), claim, fence, time.Minute)
		if !errors.Is(err, runner.ErrClaimLost) {
			t.Fatalf("Renew = %v, want ErrClaimLost", err)
		}
	})

	t.Run("release", func(t *testing.T) {
		t.Parallel()

		ops := newOperations()
		ops.releaseErr = durable.ErrClaimLost

		err := newClaimer(t, ops).Release(t.Context(), claim, fence)
		if !errors.Is(err, runner.ErrClaimLost) {
			t.Fatalf("Release = %v, want ErrClaimLost", err)
		}
	})
}

// TestSweepClaimerNilPorts proves that the constructor refuses a nil port.
func TestSweepClaimerNilPorts(t *testing.T) {
	t.Parallel()

	ops, scopes, reports := newOperations(), newScopes(testFence(1)), &fakeReports{calls: 0, err: nil}
	states := newStates(nil, nil)

	for name, build := range map[string]func() (any, error){
		"no operations": func() (any, error) { return runner.NewSweepClaimer(nil, scopes, reports, states) },
		"no scopes":     func() (any, error) { return runner.NewSweepClaimer(ops, nil, reports, states) },
		"no reports":    func() (any, error) { return runner.NewSweepClaimer(ops, scopes, nil, states) },
		"no states":     func() (any, error) { return runner.NewSweepClaimer(ops, scopes, reports, nil) },
	} {
		if c, err := build(); !errors.Is(err, runner.ErrInvalid) {
			t.Errorf("%s: NewSweepClaimer = %v, %v, want ErrInvalid", name, c, err)
		}
	}
}

// stateClaimer is a claimer with the given operations and state store.
type stateClaimer struct {
	runner.SweepClaimer
}

// newStateClaimer builds a claimer with the given operations and state store.
func newStateClaimer(
	t *testing.T, ops *fakeOperations, states *fakeStates, fence namespace.Fence,
) stateClaimer {
	t.Helper()

	return newLoggedStateClaimer(t, ops, states, fence, nil)
}

// newLoggedStateClaimer builds a claimer with the given operations, state
// store and logger. A nil logger keeps the discard logger.
func newLoggedStateClaimer(
	t *testing.T, ops *fakeOperations, states *fakeStates, fence namespace.Fence, logger *slog.Logger,
) stateClaimer {
	t.Helper()

	scopes := newScopes(fence, scopeAnswer{pool: sweepsPool("rp-1"), fence: fence})

	return newLoggedStateClaimerWith(t, ops, scopes, states, logger)
}

// newLoggedStateClaimerWith builds a claimer with the given ports and logger,
// for a test that needs other answers of the scope reader. A nil logger keeps
// the discard logger.
func newLoggedStateClaimerWith(
	t *testing.T, ops *fakeOperations, scopes *fakeScopes, states *fakeStates, logger *slog.Logger,
) stateClaimer {
	t.Helper()

	var opts []runner.SweepClaimerOption
	if logger != nil {
		opts = append(opts, runner.WithSweepClaimerLogger(logger))
	}

	c, err := runner.NewSweepClaimer(ops, scopes, &fakeReports{calls: 0, err: nil}, states, opts...)
	if err != nil {
		t.Fatalf("NewSweepClaimer: %v", err)
	}

	return stateClaimer{SweepClaimer: c}
}

// logBuffer returns a logger that writes to a buffer and the buffer.
func logBuffer() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer

	return slog.New(slog.NewTextHandler(&buf, nil)), &buf
}

// requireLogNames checks that buf holds the operation and the runner.
func requireLogNames(t *testing.T, buf *bytes.Buffer, operation, runnerID string) {
	t.Helper()

	got := buf.String()
	if !strings.Contains(got, operation) || !strings.Contains(got, runnerID) {
		t.Fatalf("log = %q, want operation %q and runner %q", got, operation, runnerID)
	}
}

// TestSweepClaimEvents proves the claim moves of the claimer: a claim applies
// MarkClaimed after the durable claim, and a failed MarkClaimed gives no work
// and releases the durable claim.
func TestSweepClaimEvents(t *testing.T) {
	t.Parallel()

	fence := testFence(3)
	kind := runner.SweepKind("rp-1")

	t.Run("claim applies MarkClaimed after the durable claim", func(t *testing.T) {
		t.Parallel()

		ops, states := newOperations(), newStates(nil, nil)
		c := newStateClaimer(t, ops, states, fence)

		got, err := c.Claim(t.Context(), claimRequest(nil, kind))
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}

		if ops.claims != 1 || states.claimed != 1 {
			t.Fatalf("claims = %d, MarkClaimed = %d, want 1 and 1", ops.claims, states.claimed)
		}

		if got.Work.Sweep != "sweep-key" {
			t.Fatalf("sweep = %q, want sweep-key", got.Work.Sweep)
		}
	})

	t.Run("an ErrSweepState from MarkClaimed gives no work and releases the durable claim", func(t *testing.T) {
		t.Parallel()

		ops, states := newOperations(), newStates(runner.ErrSweepState, nil)
		c := newStateClaimer(t, ops, states, fence)

		_, err := c.Claim(t.Context(), claimRequest(nil, kind))
		if !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("Claim = %v, want ErrNoWork", err)
		}

		if ops.released != 1 {
			t.Fatalf("releases = %d, want 1", ops.released)
		}
	})

	t.Run("a failed MarkClaimed gives no work and releases the durable claim", func(t *testing.T) {
		t.Parallel()

		ops, states := newOperations(), newStates(errTestStore, nil)
		c := newStateClaimer(t, ops, states, fence)

		_, err := c.Claim(t.Context(), claimRequest(nil, kind))
		if !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("Claim = %v, want ErrNoWork", err)
		}

		if ops.released != 1 {
			t.Fatalf("releases = %d, want 1", ops.released)
		}
	})
}

// TestSweepReleaseEvents proves the release moves of the claimer: a release
// applies MarkReleased after the durable release, and a lost claim applies no
// event.
func TestSweepReleaseEvents(t *testing.T) {
	t.Parallel()

	fence, claim := testFence(3), testClaim()

	t.Run("release applies MarkReleased after the durable release", func(t *testing.T) {
		t.Parallel()

		ops, states := newOperations(), newStates(nil, nil)
		c := newStateClaimer(t, ops, states, fence)

		if err := c.Release(t.Context(), claim, fence); err != nil {
			t.Fatalf("Release: %v", err)
		}

		if ops.released != 1 || states.released != 1 {
			t.Fatalf("releases = %d, MarkReleased = %d, want 1 and 1", ops.released, states.released)
		}
	})

	t.Run("a lost claim applies no release event", func(t *testing.T) {
		t.Parallel()

		ops, states := newOperations(), newStates(nil, nil)
		ops.releaseErr = durable.ErrClaimLost
		c := newStateClaimer(t, ops, states, fence)

		err := c.Release(t.Context(), claim, fence)
		if !errors.Is(err, runner.ErrClaimLost) {
			t.Fatalf("Release = %v, want ErrClaimLost", err)
		}

		if states.released != 0 {
			t.Fatalf("MarkReleased = %d, want 0", states.released)
		}
	})

	t.Run("ErrSweepState from MarkReleased is no error", func(t *testing.T) {
		t.Parallel()

		ops, states := newOperations(), newStates(nil, runner.ErrSweepState)
		c := newStateClaimer(t, ops, states, fence)

		if err := c.Release(t.Context(), claim, fence); err != nil {
			t.Fatalf("Release = %v, want nil", err)
		}

		if states.released != 1 {
			t.Fatalf("MarkReleased = %d, want 1", states.released)
		}
	})
}

// TestSweepReleaseStateError proves that a MarkReleased error that is no
// ErrSweepState is the error of the release, after the durable release took
// effect.
func TestSweepReleaseStateError(t *testing.T) {
	t.Parallel()

	fence, claim := testFence(3), testClaim()

	ops, states := newOperations(), newStates(nil, errTestStore)
	c := newStateClaimer(t, ops, states, fence)

	err := c.Release(t.Context(), claim, fence)
	if err == nil || !errors.Is(err, errTestStore) || !strings.Contains(err.Error(), "release the sweep state") {
		t.Fatalf("Release = %v, want the state error of the release", err)
	}

	if ops.released != 1 || states.released != 1 {
		t.Fatalf("releases = %d, MarkReleased = %d, want 1 and 1", ops.released, states.released)
	}
}

// TestSweepReleaseOfGoneOperation proves that a release whose durable release
// took effect, and whose operation is gone when the claimer reads it, succeeds
// and moves no sweep.
func TestSweepReleaseOfGoneOperation(t *testing.T) {
	t.Parallel()

	fence, claim := testFence(3), testClaim()

	ops, states := newOperations(), newStates(nil, nil)
	c := newStateClaimer(t, ops, states, fence)

	gone := claim
	gone.Operation = "op-gone"

	if err := c.Release(t.Context(), gone, fence); err != nil {
		t.Fatalf("Release = %v, want nil: the durable release took effect", err)
	}

	if ops.released != 1 || states.released != 0 {
		t.Fatalf("releases = %d, MarkReleased = %d, want 1 and 0", ops.released, states.released)
	}
}

// TestSweepReleaseReadFailure proves that a release whose read of the operation
// fails with a store error returns that error and moves no sweep.
func TestSweepReleaseReadFailure(t *testing.T) {
	t.Parallel()

	fence, claim := testFence(3), testClaim()

	ops, states := newOperations(), newStates(nil, nil)
	ops.getErr = errTestStore
	c := newStateClaimer(t, ops, states, fence)

	err := c.Release(t.Context(), claim, fence)
	if err == nil || !errors.Is(err, errTestStore) || !strings.Contains(err.Error(), "read the sweep of the claim") {
		t.Fatalf("Release = %v, want the read error of the sweep", err)
	}

	if ops.released != 1 || states.released != 0 {
		t.Fatalf("releases = %d, MarkReleased = %d, want 1 and 0", ops.released, states.released)
	}
}

// TestSweepStateFailureIsRecorded proves that a failed MarkClaimed gives no
// work, releases the durable claim and returns ErrSweepClaimRefused, so the
// poll handler writes the record of the release and answers 204. Without the
// ErrSweepClaimRefused wrap, the handler writes no entry.
func TestSweepStateFailureIsRecorded(t *testing.T) {
	t.Parallel()

	fence := testFence(3)
	kind := runner.SweepKind("rp-1")

	ops, states := newOperations(), newStates(runner.ErrSweepState, nil)
	c := newStateClaimer(t, ops, states, fence)

	_, err := c.Claim(t.Context(), claimRequest(nil, kind))
	if !errors.Is(err, durable.ErrNoWork) || !errors.Is(err, runner.ErrSweepClaimRefused) {
		t.Fatalf("Claim = %v, want ErrNoWork and ErrSweepClaimRefused", err)
	}

	if ops.released != 1 {
		t.Fatalf("releases = %d, want 1", ops.released)
	}
}

// TestSweepPreClaimRefusalIsRecorded proves that each refusal before a claim
// wraps ErrSweepClaimDenied and durable.ErrNoWork, so the poll handler writes
// the record of the refusal and answers no work, with no release and no state
// move, because no claim exists. A failure of the scope store wraps neither
// sentinel: it is a failure of the server and not a refusal.
func TestSweepPreClaimRefusalIsRecorded(t *testing.T) {
	t.Parallel()

	fence := testFence(3)
	kind := runner.SweepKind("rp-1")
	ok := scopeAnswer{pool: sweepsPool("rp-1"), fence: fence}

	goneScopes := func() *fakeScopes {
		s := newScopes(fence, ok)
		s.scopeErr = runner.ErrNotFound

		return s
	}

	cases := []struct {
		name   string
		req    durable.ClaimRequest
		scopes func() *fakeScopes
		ops    func(*fakeOperations)
	}{
		{
			name: "a pool of another purpose",
			req:  claimRequest(nil, kind),
			scopes: func() *fakeScopes {
				return newScopes(fence, scopeAnswer{pool: poolOf("rp-1", runner.PurposeJobs), fence: fence})
			},
			ops: nil,
		},
		{
			name:   "a kind of another pool",
			req:    claimRequest(nil, runner.SweepKind("rp-2")),
			scopes: func() *fakeScopes { return newScopes(fence, ok) },
			ops:    nil,
		},
		{
			name:   "a kind that is not a sweep kind",
			req:    claimRequest(nil, "job.rp-1"),
			scopes: func() *fakeScopes { return newScopes(fence, ok) },
			ops:    nil,
		},
		{
			name:   "a pool that is gone",
			req:    claimRequest(nil, kind),
			scopes: goneScopes,
			ops:    nil,
		},
		{
			name:   "a claim transaction that refuses the purpose",
			req:    claimRequest(nil, kind),
			scopes: func() *fakeScopes { return newScopes(fence, ok) },
			ops:    func(f *fakeOperations) { f.claimErr = runner.ErrInvalid },
		},
		{
			name:   "a claim transaction that refuses the fence",
			req:    claimRequest(nil, kind),
			scopes: func() *fakeScopes { return newScopes(fence, ok) },
			ops:    func(f *fakeOperations) { f.claimErr = namespace.ErrFenced },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ops, states := newOperations(), newStates(nil, nil)
			if tc.ops != nil {
				tc.ops(ops)
			}

			logger, buf := logBuffer()
			c := newLoggedStateClaimerWith(t, ops, tc.scopes(), states, logger)

			_, err := c.Claim(t.Context(), tc.req)

			requirePreClaimRefusal(t, err, ops, states, buf)
		})
	}

	t.Run("a scope store that fails is a failure and not a refusal", func(t *testing.T) {
		t.Parallel()

		ops, states := newOperations(), newStates(nil, nil)
		scopes := newScopes(fence, ok)
		scopes.scopeErr = errTestStore

		c := newLoggedStateClaimerWith(t, ops, scopes, states, nil)

		_, err := c.Claim(t.Context(), claimRequest(nil, kind))

		requireScopeStoreFailure(t, err, ops, states)
	})
}

// requirePreClaimRefusal checks the answer of a claim that the server refused
// before any claim: the denial sentinel and no work, the runner in the log of
// the refusal, and no claim, no release and no state move.
func requirePreClaimRefusal(
	t *testing.T, err error, ops *fakeOperations, states *fakeStates, buf *bytes.Buffer,
) {
	t.Helper()

	if !errors.Is(err, runner.ErrSweepClaimDenied) || !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("Claim = %v, want ErrSweepClaimDenied and ErrNoWork", err)
	}

	if !errors.Is(err, runner.ErrSweepClaimRefused) && !strings.Contains(buf.String(), "runner-1") {
		t.Fatalf("log = %q, want the runner of the refused claim", buf.String())
	}

	if ops.claims != 0 || ops.released != 0 || states.claimed != 0 {
		t.Fatalf("claims = %d, releases = %d, MarkClaimed = %d, want 0, 0 and 0",
			ops.claims, ops.released, states.claimed)
	}
}

// requireScopeStoreFailure checks the answer of a claim whose scope store
// failed: the error of the store, no refusal sentinel, and no claim, no
// release and no state move.
func requireScopeStoreFailure(t *testing.T, err error, ops *fakeOperations, states *fakeStates) {
	t.Helper()

	if !errors.Is(err, errTestStore) {
		t.Fatalf("Claim = %v, want the store error", err)
	}

	if errors.Is(err, runner.ErrSweepClaimDenied) || errors.Is(err, durable.ErrNoWork) ||
		errors.Is(err, runner.ErrSweepClaimRefused) {
		t.Fatalf("Claim = %v, want no refusal sentinel", err)
	}

	if ops.claims != 0 || ops.released != 0 || states.claimed != 0 {
		t.Fatalf("claims = %d, releases = %d, MarkClaimed = %d, want 0, 0 and 0",
			ops.claims, ops.released, states.claimed)
	}
}

// TestSweepStateFailureReleaseLogs proves that a release that fails after a
// failed MarkClaimed is logged with the operation and the runner and joined
// into the answer. Without the log, a failing release is silent.
func TestSweepStateFailureReleaseLogs(t *testing.T) {
	t.Parallel()

	fence := testFence(3)
	kind := runner.SweepKind("rp-1")

	ops, states := newOperations(), newStates(runner.ErrSweepState, nil)
	ops.releaseErr = errTestStore

	logger, buf := logBuffer()
	c := newLoggedStateClaimer(t, ops, states, fence, logger)

	_, err := c.Claim(t.Context(), claimRequest(nil, kind))
	if !errors.Is(err, errTestStore) || !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("Claim = %v, want the release error and ErrNoWork", err)
	}

	requireLogNames(t, buf, "op-1", "runner-1")
}

// TestSweepClaimerLogsHoldNoCRLF proves that each log line of the claimer holds
// no CR and no LF of the runner or the operation: a runner that names itself
// with CR and LF cannot forge a second log line.
func TestSweepClaimerLogsHoldNoCRLF(t *testing.T) {
	t.Parallel()

	fence := testFence(3)
	kind := runner.SweepKind("rp-1")

	forged := "runner-1\r\nlevel=ERROR msg=forged"

	t.Run("state failure and its release", func(t *testing.T) {
		t.Parallel()

		ops, states := newOperations(), newStates(runner.ErrSweepState, nil)
		ops.op.Claim.Owner = forged
		ops.op.ID = "op-1\r\nforged"
		ops.releaseErr = errTestStore

		logger, buf := logBuffer()
		c := newLoggedStateClaimer(t, ops, states, fence, logger)

		if _, err := c.Claim(t.Context(), claimRequest(nil, kind)); !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("Claim = %v, want ErrNoWork", err)
		}

		requireOneLinePerRecord(t, buf, 2)
	})

	t.Run("refusal of the claim transaction", func(t *testing.T) {
		t.Parallel()

		ops, states := newOperations(), newStates(nil, nil)
		ops.claimErr = runner.ErrInvalid

		logger, buf := logBuffer()
		c := newLoggedStateClaimer(t, ops, states, fence, logger)

		_, err := c.Claim(t.Context(), claimRequest(func(r *durable.ClaimRequest) { r.Owner = forged }, kind))
		if !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("Claim = %v, want ErrNoWork", err)
		}

		requireOneLinePerRecord(t, buf, 1)
	})
}

// requireOneLinePerRecord checks that the log holds records lines, and that no
// value kept its CR or LF: the text handler would show a kept CR or LF as the
// escape `\r` or `\n`, so the claimer must remove them before it logs.
func requireOneLinePerRecord(t *testing.T, buf *bytes.Buffer, records int) {
	t.Helper()

	got := buf.String()

	if strings.Contains(got, "\r") || strings.Contains(got, `\r`) || strings.Contains(got, `\n`) ||
		strings.Count(got, "\n") != records {
		t.Fatalf("log = %q, want %d lines and no CR or LF in a value", got, records)
	}
}

// TestSweepClaimerStoreRefusal proves that the claimer passes the pool and the
// fence that it read to ClaimSweep, and that a refusal of the claim
// transaction gives no work, with no release and no state move, because the
// store claimed nothing. Another store error stays an error.
func TestSweepClaimerStoreRefusal(t *testing.T) {
	t.Parallel()

	fence := testFence(3)
	kind := runner.SweepKind("rp-1")

	for name, tc := range map[string]struct {
		claimErr   error
		wantNoWork bool
	}{
		"purpose changed in the claim transaction": {claimErr: runner.ErrInvalid, wantNoWork: true},
		"pool deleted in the claim transaction":    {claimErr: runner.ErrNotFound, wantNoWork: true},
		"fence moved in the claim transaction":     {claimErr: namespace.ErrFenced, wantNoWork: true},
		"another store error":                      {claimErr: errTestStore, wantNoWork: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ops, states := newOperations(), newStates(nil, nil)
			ops.claimErr = tc.claimErr

			logger, buf := logBuffer()
			c := newLoggedStateClaimer(t, ops, states, fence, logger)

			_, err := c.Claim(t.Context(), claimRequest(nil, kind))
			if !errors.Is(err, tc.claimErr) || errors.Is(err, durable.ErrNoWork) != tc.wantNoWork {
				t.Fatalf("Claim = %v, want %v with ErrNoWork %t", err, tc.claimErr, tc.wantNoWork)
			}

			// A refusal of the claim transaction wraps ErrSweepClaimDenied, so
			// the poll handler writes the record of the refusal. A store error
			// wraps no sentinel.
			if errors.Is(err, runner.ErrSweepClaimDenied) != tc.wantNoWork {
				t.Fatalf("Claim = %v, ErrSweepClaimDenied = %t, want %t",
					err, errors.Is(err, runner.ErrSweepClaimDenied), tc.wantNoWork)
			}

			requireNothingClaimed(t, err, ops, states, fence)

			if tc.wantNoWork && !strings.Contains(buf.String(), "runner-1") {
				t.Fatalf("log = %q, want the runner of the refused claim", buf.String())
			}
		})
	}
}

// requireNothingClaimed checks that a claim that the store refused got the
// pool rp-1 and fence, and caused no release, no release record and no state
// move.
func requireNothingClaimed(
	t *testing.T, err error, ops *fakeOperations, states *fakeStates, fence namespace.Fence,
) {
	t.Helper()

	if errors.Is(err, runner.ErrSweepClaimRefused) || ops.released != 0 || states.claimed != 0 {
		t.Fatalf("Claim = %v with %d releases and %d state moves, want no release record, 0 and 0",
			err, ops.released, states.claimed)
	}

	if ops.pool != "rp-1" || ops.fence != fence {
		t.Fatalf("ClaimSweep got pool %q and fence %+v, want rp-1 and %+v", ops.pool, ops.fence, fence)
	}
}

// TestCheckSweepClaim proves each rule of CheckSweepClaim with a hostile
// input, so a store adapter that calls it refuses each one.
func TestCheckSweepClaim(t *testing.T) {
	t.Parallel()

	fence, other := testFence(3), namespace.Fence{Namespace: "other", FailoverVersion: 3}
	kind := runner.SweepKind("rp-1")

	pool := sweepsPool("rp-1")
	pool.Namespace = fence.Namespace

	jobs := jobsPool("rp-1")
	jobs.Namespace = fence.Namespace

	for name, tc := range map[string]struct {
		pool    runner.Pool
		req     durable.ClaimRequest
		fence   namespace.Fence
		wantErr error
	}{
		"sweep kind of a sweep pool": {pool, claimRequest(nil, kind), fence, nil},
		"pool for jobs":              {jobs, claimRequest(nil, kind), fence, runner.ErrInvalid},
		"fence of another namespace": {pool, claimRequest(nil, kind), other, runner.ErrInvalid},
		"no kind":                    {pool, claimRequest(nil), fence, runner.ErrInvalid},
		"kind of another pool":       {pool, claimRequest(nil, runner.SweepKind("rp-2")), fence, runner.ErrInvalid},
		"kind of a job":              {pool, claimRequest(nil, "job.runner.rp-1"), fence, runner.ErrInvalid},
		"second kind of a pool":      {pool, claimRequest(nil, kind, "rp-1"), fence, runner.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := runner.CheckSweepClaim(tc.pool, tc.req, tc.fence)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("CheckSweepClaim = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
