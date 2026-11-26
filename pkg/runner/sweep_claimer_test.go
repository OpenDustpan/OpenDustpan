package runner_test

import (
	"context"
	"errors"
	"io"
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
// last answer for the later calls.
type fakeScopes struct {
	answers []scopeAnswer
	calls   int
	current namespace.Fence
}

func newScopes(current namespace.Fence, answers ...scopeAnswer) *fakeScopes {
	return &fakeScopes{answers: answers, calls: 0, current: current}
}

func (f *fakeScopes) Scope(_ context.Context, _ durable.Kind) (runner.Pool, namespace.Fence, error) {
	i := min(f.calls, len(f.answers)-1)
	f.calls++

	return f.answers[i].pool, f.answers[i].fence, nil
}

func (f *fakeScopes) Fence(_ context.Context, _ namespace.Name) (namespace.Fence, error) {
	return f.current, nil
}

type fakeOperations struct {
	claims   int
	released int
	op       durable.Operation
	// extendErr and releaseErr are what Extend and Release return.
	extendErr  error
	releaseErr error
}

func newOperations() *fakeOperations {
	var op durable.Operation

	op.ID, op.Key, op.Claim = "op-1", "sweep-key", testClaim()

	return &fakeOperations{claims: 0, released: 0, op: op, extendErr: nil, releaseErr: nil}
}

func (f *fakeOperations) Claim(_ context.Context, _ durable.ClaimRequest) (durable.Operation, error) {
	f.claims++

	return f.op, nil
}

func (f *fakeOperations) Extend(_ context.Context, c durable.Claim, _ time.Duration) (durable.Claim, error) {
	return c, f.extendErr
}

func (f *fakeOperations) Release(_ context.Context, _ durable.Claim) error {
	f.released++

	return f.releaseErr
}

func (f *fakeOperations) Get(_ context.Context, id durable.ID) (durable.Operation, error) {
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
}

// claimed is the case of a claim that works.
func claimed(name string, req durable.ClaimRequest, answers ...scopeAnswer) claimCase {
	return claimCase{name: name, req: req, answers: answers, wantErr: nil, wantClaims: 1, wantFreed: 0}
}

// refused is the case of a request that the claimer refuses before the claim.
func refused(name string, req durable.ClaimRequest, answers ...scopeAnswer) claimCase {
	return claimCase{name: name, req: req, answers: answers, wantErr: runner.ErrInvalid, wantClaims: 0, wantFreed: 0}
}

// released is the case of a claim that the claimer takes back after a change of
// the pool.
func released(name string, wantErr error, req durable.ClaimRequest, answers ...scopeAnswer) claimCase {
	return claimCase{name: name, req: req, answers: answers, wantErr: wantErr, wantClaims: 1, wantFreed: 1}
}

// checkClaimResult checks the answer of Claim: the claim of the operation for
// no error, and an error that wraps wantErr, with no claim, otherwise.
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
	// handler writes the record of the release.
	if got := errors.Is(err, runner.ErrSweepClaimRefused); got != wasReleased {
		t.Fatalf("Claim error = %v, ErrSweepClaimRefused = %t, want %t", err, got, wasReleased)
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
		refused("no owner gets no work", claimRequest(func(r *durable.ClaimRequest) { r.Owner = "" }, kind), ok),
		refused("lease that is not positive gets no work",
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

	scopes := newScopes(fence, scopeAnswer{pool: sweepsPool("rp-1"), fence: fence})

	c, err := runner.NewSweepClaimer(ops, scopes, &fakeReports{calls: 0, err: nil}, states)
	if err != nil {
		t.Fatalf("NewSweepClaimer: %v", err)
	}

	return stateClaimer{SweepClaimer: c}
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

	t.Run("a failed MarkClaimed gives no work and releases the durable claim", func(t *testing.T) {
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

	t.Run("an ErrSweepState from MarkClaimed gives no work", func(t *testing.T) {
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
