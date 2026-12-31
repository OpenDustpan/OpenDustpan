package workspacetest

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/internal/wholeclaim"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// wholeCases lists the conformance cases of the claim of the whole workspace.
func wholeCases() []struct {
	name string
	run  func(t *testing.T, w *claimWorld)
} {
	return []struct {
		name string
		run  func(t *testing.T, w *claimWorld)
	}{
		{"whole claim: every other claim waits, and the runner of the job gets it back", wholeHolder},
		{"whole claim: the claim with addresses of the same plan ends", wholeReplacesAddresses},
		{"whole claim: the base is explicit and current", wholeBase},
		{"whole claim: a claim whose lease ended does not hold the workspace", wholeExpired},
		{"whole claim: hostile requests", wholeHostile},
		{"whole claim: hostile records", wholeHostileRecords},
	}
}

// wholeRequest returns the request of claimJob1 on the base of acme.
func (w *claimWorld) wholeRequest() wholeclaim.Request {
	return wholeclaim.Request{
		JobID: claimJob1, PlanID: claimplantest.ManagedID(claimJob1), Base: w.baseAcme, NoState: false, At: w.now(),
	}
}

// take calls Take in a transaction of the store.
func (w *claimWorld) take(t *testing.T, req wholeclaim.Request) (workspace.Claim, error) {
	t.Helper()

	var got workspace.Claim

	err := w.backend.WithClaims(t.Context(), w.wsAcme, w.acme, func(tx workspace.ClaimTx) error {
		var takeErr error

		got, takeErr = wholeclaim.Take(t.Context(), tx, req)

		return takeErr
	})

	return got, err
}

func wholeHolder(t *testing.T, w *claimWorld) {
	t.Helper()
	w.useStrictPlans(t)

	held, err := w.take(t, w.wholeRequest())
	if err != nil {
		t.Fatalf("take = %v", err)
	}

	w.checkStoredWhole(t, held.ID)

	// The runner of the job names addresses for the same plan: it gets the claim
	// that it has, and nothing is stored.
	if got := w.register(t, claimJob1, "aws_instance.a"); got.ID != held.ID {
		t.Fatalf("claim of the runner of the job = %s, want %s", got.ID, held.ID)
	}

	w.wantTurns(t, claimJob2, &held, workspace.StrictWholeWorkspace, "aws_instance.b")

	_, err = w.registry.Register(t.Context(), w.request("", "aws_instance.d"), w.acme)
	if !errors.Is(err, workspace.ErrClaimOverlap) {
		t.Fatalf("claim of the wrapper = %v, want ErrClaimOverlap", err)
	}

	other := w.wholeRequest()
	other.JobID, other.PlanID = claimJob2, claimplantest.ManagedID(claimJob2)
	_, err = w.take(t, other)

	blocked, _ := errors.AsType[*wholeclaim.HeldError](err)
	if blocked == nil || blocked.Claim != held.ID || blocked.Job != claimJob1 ||
		!errors.Is(err, workspace.ErrClaimOverlap) {
		t.Fatalf("take of another job = %v, want the claim %s of %s", err, held.ID, claimJob1)
	}

	w.wantAccepted(t, w.wsAcme, 1)
}

// checkStoredWhole checks that the store holds one claim, the claim id of the whole
// workspace.
func (w *claimWorld) checkStoredWhole(t *testing.T, id string) {
	t.Helper()

	stored := w.list(t, w.wsAcme)
	if len(stored) != 1 || stored[0].ID != id || stored[0].StrictCase != workspace.StrictWholeWorkspace ||
		len(stored[0].Addresses) != 0 || stored[0].Base != w.baseAcme || stored[0].NoState {
		t.Fatalf("stored claims = %+v, want the claim of the whole workspace", stored)
	}
}

func wholeReplacesAddresses(t *testing.T, w *claimWorld) {
	t.Helper()
	w.useStrictPlans(t)

	w.storePlan(t, claimJob1, claimplantest.ManagedID(claimJob1))

	first := w.register(t, claimJob1, "aws_instance.a")

	held, err := w.take(t, w.wholeRequest())
	if err != nil || held.ID == first.ID {
		t.Fatalf("take after a claim with addresses = %s, %v; want a new claim", held.ID, err)
	}

	w.wantAccepted(t, w.wsAcme, 1)
	w.wantEndEntry(t, first.ID, workspace.ClaimEndedByWholeClaim, claimJob1)
}

func wholeBase(t *testing.T, w *claimWorld) {
	t.Helper()

	// The workspace has no current version yet: only the mark for no state is good.
	old := w.wholeRequest()

	var touched *workspace.TouchedBaseError
	if _, err := w.take(t, old); !errors.As(err, &touched) || touched.Version != "" {
		t.Fatalf("take on a base before the first state version = %v, want TouchedBaseError", err)
	}

	first := w.wholeRequest()
	first.Base, first.NoState = "", true

	// A first version that comes after the plan makes the mark stale.
	w.useStrictPlans(t)

	if _, err := w.take(t, first); !errors.As(err, &touched) || touched.Version != w.baseAcme {
		t.Fatalf("take with no state after the first version = %v, want a stale base that names %s", err, w.baseAcme)
	}

	w.wantCount(t, w.wsAcme, 0)
}

func wholeExpired(t *testing.T, w *claimWorld) {
	t.Helper()
	w.useStrictPlans(t)

	wrapper, err := w.registry.Register(t.Context(), w.request("", "aws_instance.w"), w.acme)
	if err != nil {
		t.Fatalf("register the wrapper claim = %v", err)
	}

	endExpired := func(id string, at time.Time) error {
		return w.backend.WithClaims(t.Context(), w.wsAcme, w.acme, func(tx workspace.ClaimTx) error {
			return tx.EndExpired(t.Context(), id, at)
		})
	}

	// The store itself refuses the end of a live claim and of a claim that is not there.
	early := wrapper.LeaseEndsAt.Add(-time.Millisecond)
	for name, id := range map[string]string{"a live claim": wrapper.ID, "no claim": "clm-none"} {
		if endErr := endExpired(id, early); !errors.Is(endErr, workspace.ErrClaimNotFound) {
			t.Errorf("%s: EndExpired = %v, want ErrClaimNotFound", name, endErr)
		}
	}

	req := w.wholeRequest()
	req.At = early

	if _, takeErr := w.take(t, req); !errors.Is(takeErr, workspace.ErrClaimOverlap) {
		t.Fatalf("take before the lease ended = %v, want ErrClaimOverlap", takeErr)
	}

	req.At = wrapper.LeaseEndsAt

	held, err := w.take(t, req)
	if err != nil {
		t.Fatalf("take after the lease ended = %v", err)
	}

	w.wantAccepted(t, w.wsAcme, 1)
	w.wantEndEntry(t, wrapper.ID, workspace.ClaimEndedByExpiry, "")

	// The claim of a job has no lease, so it never ends this way.
	if err = endExpired(held.ID, req.At.Add(time.Hour)); !errors.Is(err, workspace.ErrClaimNotFound) {
		t.Fatalf("EndExpired of a claim with no lease = %v, want ErrClaimNotFound", err)
	}
}

func wholeHostile(t *testing.T, w *claimWorld) {
	t.Helper()
	w.useStrictPlans(t)

	for _, c := range []struct {
		name   string
		mutate func(r *wholeclaim.Request)
	}{
		{"no job", func(r *wholeclaim.Request) { r.JobID = "" }},
		{"no time", func(r *wholeclaim.Request) { r.At = time.Time{} }},
		{"no base and no mark", func(r *wholeclaim.Request) { r.Base = "" }},
		{"a base and the mark", func(r *wholeclaim.Request) { r.NoState = true }},
	} {
		req := w.wholeRequest()
		c.mutate(&req)

		if _, err := w.take(t, req); !errors.Is(err, workspace.ErrClaimInvalid) {
			t.Errorf("%s: take = %v, want ErrClaimInvalid", c.name, err)
		}
	}

	w.setSeedLock(t, seedHeldLock())

	locked, _ := errors.AsType[*wholeclaim.LockedError](second(w.take(t, w.wholeRequest())))
	if locked == nil || locked.Holder != seedHolder {
		t.Fatalf("take of a locked workspace = %v, want the holder %s", locked, seedHolder)
	}

	w.wantCount(t, w.wsAcme, 0)
}

// second returns the error of a call that also returns a claim.
func second(_ workspace.Claim, err error) error { return err }

// wholeHostileRecords sends records that Take never makes straight
// to the store.
func wholeHostileRecords(t *testing.T, w *claimWorld) {
	t.Helper()
	w.useStrictPlans(t)

	for i, c := range []struct {
		name   string
		mutate func(c *workspace.Claim)
	}{
		{"a whole claim with an address", func(c *workspace.Claim) {
			c.StrictCase = workspace.StrictWholeWorkspace
		}},
		{"a whole claim with no base and no mark", func(c *workspace.Claim) {
			c.StrictCase, c.Addresses, c.Base = workspace.StrictWholeWorkspace, []string{}, ""
		}},
		{"a whole claim with a base and the mark", func(c *workspace.Claim) {
			c.StrictCase, c.Addresses, c.NoState = workspace.StrictWholeWorkspace, []string{}, true
		}},
		{"a claim with addresses and the mark", func(c *workspace.Claim) { c.Base, c.NoState = "", true }},
	} {
		claim := w.claimRecord("clm-w" + strconv.Itoa(i))
		c.mutate(&claim)

		if err := w.insertClaim(t, claim, claimEntry(w.acme)); !errors.Is(err, workspace.ErrClaimInvalid) {
			t.Errorf("%s: insert = %v, want ErrClaimInvalid", c.name, err)
		}
	}

	w.wantCount(t, w.wsAcme, 0)
}
