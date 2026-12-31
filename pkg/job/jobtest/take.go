//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package jobtest

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// takeCases returns the cases of the claim of the whole workspace that the store
// makes when a runner takes an apply phase. They run for a harness whose database
// holds the state versions and the claims.
func takeCases() []suiteCase {
	return []suiteCase{
		{"take: the claim of the apply phase claims the whole workspace, and a takeover keeps it", testTakeClaims},
		{"take: a phase with no plan claims from the current state version", testTakeNoPlan},
		{"take: a claim of another holder blocks the job and changes nothing else", testTakeHeld},
		{"take: the lock of the workspace blocks the job", testTakeToolLock},
		{"take: another state version sends the job back to plan again", testTakeStale},
		{"take: the claim of an older plan of the job ends", testTakeEndsOldClaim},
		{"take: a claim of the wrapper whose lease ended does not block the job", testTakeExpired},
		{"take: a held takeover ends the claim, and the next take makes a new one", testTakeHeldAgain},
		{"take: a job ends when its workspace was deleted under the claim", testTakeDeleted},
		{"take: the sweep ends the expired claim of a deleted workspace", testSweepDeleted},
		{"take: a stack has no claim", testTakeStack},
		{"take: a failed audit append leaves no claim and no running phase", testTakeAuditFails},
		{"take: of a take and a claim of the wrapper at the same time, one wins", testTakeRace},
	}
}

// takeWrapper is the person with the local wrapper in the take cases.
const takeWrapper = "pat"

// readyApply stores a dispatched apply job of the unit of f. Its plan read the
// state version base, which is empty for a workspace with no state.
func readyApply(t *testing.T, h Harness, f fixture, base string) job.Job {
	t.Helper()

	made := time.Now()

	j := newJob(f.unit, job.OperationApply, "")
	j.Spec.Steps = append(j.Spec.Steps, changeSteps()...)
	j.Current = 1
	j.Phases[0].StateVersion = base
	j.Phases[0].Plan = &job.PlanRef{
		ID: "pln-" + string(j.ID), ItemKey: secret.NewItemKeyID(), StateVersion: base, Parts: nil,
		CreatedAt: made, ExpiresAt: history.ExpiresAt(made, history.DefaultRetention), RedactedAt: time.Time{},
	}

	stored := storedJob(t, h, f, j)
	stored = allowPlan(t, h, f, &stored)

	return apply(t, h, f, dispatch(&stored))
}

// claimsOf returns the claims of the workspace of f.
func claimsOf(t *testing.T, h Harness, f fixture) []workspace.Claim {
	t.Helper()

	list, err := h.Claims.ListClaims(t.Context(), workspace.ID(f.unit.UnitID()))
	if err != nil {
		t.Fatalf("ListClaims = %v", err)
	}

	return list
}

// liveClaimOf returns the one accepted claim of the workspace of f.
func liveClaimOf(t *testing.T, h Harness, f fixture) workspace.Claim {
	t.Helper()

	live := slices.DeleteFunc(claimsOf(t, h, f), func(c workspace.Claim) bool {
		return c.State != workspace.ClaimAccepted
	})
	if len(live) != 1 {
		t.Fatalf("accepted claims = %+v, want one", live)
	}

	return live[0]
}

// wrapperClaim returns a live claim of the local wrapper on one address of the
// workspace of f, with its audit entry.
func wrapperClaim(f fixture) (workspace.Claim, audit.Entry) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	c := workspace.Claim{
		LastClientSerial: nil,
		ID:               "clm-wrapper",
		WorkspaceID:      workspace.ID(f.unit.UnitID()),
		Base:             claimBase,
		NoState:          false,
		Addresses:        []string{"null_resource.other"},
		Principal:        takeWrapper,
		JobID:            "",
		Trigger:          "",
		State:            workspace.ClaimAccepted,
		BlockerID:        "",
		OverlapAddress:   "",
		StrictCase:       workspace.StrictNone,
		RefusalCase:      workspace.StrictNone,
		PlanID:           "",
		StartedAt:        now,
		EndedAt:          time.Time{},
		LeaseEndsAt:      now.Add(time.Hour),
		RenewedAt:        time.Time{},
	}

	e := entry(f.unit, identity.ActionUnitClaimRegister)
	e.ObjectID = c.ID

	return c, e
}

func testTakeClaims(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, withState := range []bool{false, true} {
		at := unitAt(t, h, f, i)

		base := ""
		if withState {
			base = writeState(t, h, at, true)
		}

		j := readyApply(t, h, at, base)
		a := claimOf(t, h, runnerOne, longRenew, runnerKind(&j))
		first := liveClaimOf(t, h, at)

		checkWhole(t, &first, &j, base)
		checkTakeEntry(t, h, at, &first)
		lapse(t, h, a)

		if b := claimOf(t, h, runnerTwo, longRenew, runnerKind(&j)); b.Job.ID != j.ID {
			t.Fatalf("takeover = job %s, want %s", b.Job.ID, j.ID)
		}

		if again := liveClaimOf(t, h, at); again.ID != first.ID {
			t.Fatalf("claim after the takeover = %s, want the first claim %s", again.ID, first.ID)
		}
	}
}

// checkWhole checks that c is the claim of the whole workspace for the plan of j,
// which read the state version base.
func checkWhole(t *testing.T, c *workspace.Claim, j *job.Job, base string) {
	t.Helper()

	if c.StrictCase != workspace.StrictWholeWorkspace || len(c.Addresses) != 0 || c.JobID != string(j.ID) ||
		c.PlanID != j.Phases[0].Plan.ID || c.Base.String() != base || c.NoState != (base == "") ||
		c.Principal != history.ServerSubject || !c.LeaseEndsAt.IsZero() {
		t.Fatalf("claim of the take = %+v; want the whole workspace for the plan, base %q", *c, base)
	}
}

// unitAt returns f at its own unit with the number i.
func unitAt(t *testing.T, h Harness, f fixture, i int) fixture {
	t.Helper()

	unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", "take-"+strconv.Itoa(i))
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	return fixture{fence: f.fence, unit: unit}
}

// checkTakeEntry checks that the claim c has one entry of the server.
func checkTakeEntry(t *testing.T, h Harness, f fixture, c *workspace.Claim) {
	t.Helper()

	n := 0

	all := allEntries(t, h, f)
	for i := range all {
		e := &all[i]
		if e.ObjectID == c.ID && e.Action == string(identity.ActionUnitClaimRegister) &&
			e.Subject == history.ServerSubject && e.JobID == c.JobID && e.Outcome == audit.OutcomeSuccess {
			n++
		}
	}

	if n != 1 {
		t.Fatalf("claim %s has %d entries of the server, want 1", c.ID, n)
	}
}

func testTakeNoPlan(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	base := writeState(t, h, f, true)
	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationRefresh, steps: changeSteps()})
	claimOf(t, h, runnerOne, longRenew, runnerKind(&j))

	if c := liveClaimOf(t, h, f); c.Base.String() != base || c.PlanID != "" || c.JobID != string(j.ID) {
		t.Fatalf("claim of a refresh = %+v; want the base %s and no plan", c, base)
	}
}

// takeRefused checks that the job j is blocked with a reason that holds each text
// of names, that its operation ended, and that it has no claim.
func takeRefused(t *testing.T, h Harness, f fixture, j *job.Job, names ...string) {
	t.Helper()
	claimsNothing(t, h, runnerOne, runnerKind(j))

	got := jobOf(t, h, j.ID)
	if got.State != job.StateBlocked || got.Phases[got.Current].Claims != 0 {
		t.Fatalf("job = %s with %d claims, reason %q; want blocked with none",
			got.State, got.Phases[got.Current].Claims, got.Reason)
	}

	for _, name := range names {
		if !strings.Contains(got.Reason, name) {
			t.Fatalf("reason %q does not name %q", got.Reason, name)
		}
	}

	op, err := h.Durable.Get(t.Context(), durable.ID(got.Phases[got.Current].Operation))
	if err != nil || !op.State.Terminal() {
		t.Fatalf("operation = %s, %v; want an ended operation", op.State, err)
	}

	if slices.ContainsFunc(claimsOf(t, h, f), func(c workspace.Claim) bool { return c.JobID == string(j.ID) }) {
		t.Fatalf("the refused take left a claim of job %s", j.ID)
	}

	denied := slices.DeleteFunc(claimEntriesOf(t, h, f), func(e audit.Entry) bool {
		return e.JobID != string(j.ID) || e.Outcome != audit.OutcomeDenied || e.Reason != got.Reason
	})
	if len(denied) != 1 {
		t.Fatalf("job %s has %d entries of the refused take, want 1", j.ID, len(denied))
	}
}

func testTakeHeld(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	// The claim of the wrapper names an address that the plan of the job does
	// not name: the job is blocked all the same.
	j := readyApply(t, h, f, "")
	c, e := wrapperClaim(f)

	insertClaim(t, h, f, c, e)
	takeRefused(t, h, f, &j, c.ID, takeWrapper)

	other := unitAt(t, h, f, 0)
	k := readyApply(t, h, other, "")
	id := registerJobClaim(t, h, other, "job-other", "null_resource.other")
	takeRefused(t, h, other, &k, id, "job-other")
}

func testTakeToolLock(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	// A state write that is not final keeps the lock of its writer.
	base := writeState(t, h, f, false)
	j := readyApply(t, h, f, base)
	takeRefused(t, h, f, &j, "locked by")
}

func testTakeStale(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, withState := range []bool{false, true} {
		at := unitAt(t, h, f, i)

		base := ""
		if withState {
			base = writeState(t, h, at, true)
		}

		j := readyApply(t, h, at, base)
		writeState(t, h, at, true)
		claimsNothing(t, h, runnerOne, runnerKind(&j))

		got := jobOf(t, h, j.ID)
		if got.State != job.StateQueued || got.Wait != job.WaitNone || got.Phases[1].HeldToken == 0 {
			t.Fatalf("job = %s, wait %q, phase %+v; want queued with the token of the claim",
				got.State, got.Wait, got.Phases[1])
		}

		if list := claimsOf(t, h, at); len(list) != 0 {
			t.Fatalf("claims after a stale take = %+v, want none", list)
		}

		if res := runReconcile(t, h, 0); res.Replanned != 1 {
			t.Fatalf("reconcile after a stale take = %+v; want one job that plans again", res)
		}

		cancelJob(t, h, at, j.ID)
	}
}

func testTakeEndsOldClaim(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := readyApply(t, h, f, "")

	// registerJobClaim gives its claim the plan pln-1, which is not the plan of j.
	old := registerJobClaim(t, h, f, j.ID, "null_resource.other")
	claimOf(t, h, runnerOne, longRenew, runnerKind(&j))

	if got := claimState(t, h, f, old); got.State != workspace.ClaimEnded {
		t.Fatalf("claim of the older plan = %s, want ended", got.State)
	}

	if live := liveClaimOf(t, h, f); live.StrictCase != workspace.StrictWholeWorkspace {
		t.Fatalf("live claim = %+v, want the whole workspace", live)
	}
}

// insertClaim stores the claim c with its audit entry e.
func insertClaim(t *testing.T, h Harness, f fixture, c workspace.Claim, e audit.Entry) {
	t.Helper()

	err := h.Claims.WithClaims(t.Context(), c.WorkspaceID, f.fence, func(tx workspace.ClaimTx) error {
		return tx.Insert(t.Context(), c, e)
	})
	if err != nil {
		t.Fatalf("insert the claim %s = %v", c.ID, err)
	}
}

func testTakeExpired(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := readyApply(t, h, f, "")

	c, e := wrapperClaim(f)
	c.StartedAt = c.StartedAt.Add(-time.Hour)
	c.LeaseEndsAt = c.StartedAt.Add(time.Minute)
	insertClaim(t, h, f, c, e)

	if a := claimOf(t, h, runnerOne, longRenew, runnerKind(&j)); a.Job.ID != j.ID {
		t.Fatalf("take = job %s, want %s", a.Job.ID, j.ID)
	}

	wantClaimEnded(t, h, f, c.ID, "")

	if live := liveClaimOf(t, h, f); live.JobID != string(j.ID) {
		t.Fatalf("live claim = %+v, want the claim of job %s", live, j.ID)
	}
}

func testTakeHeldAgain(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, stop := range claimStops() {
		at := unitAt(t, h, f, i)
		j := readyApply(t, h, at, "")
		a := claimOf(t, h, runnerOne, longRenew, runnerKind(&j))
		first := liveClaimOf(t, h, at)
		end := stop.start(t, h, at)

		lapse(t, h, a)
		claimsNothing(t, h, runnerTwo, runnerKind(&j))

		// The job waits and holds nothing: another job must not end blocked by it.
		if got := jobOf(t, h, j.ID); got.State != job.StateQueued || got.Wait != stop.wait {
			t.Fatalf("%s: job = %s, wait %q; want queued, wait %q", stop.name, got.State, got.Wait, stop.wait)
		}

		wantClaimEnded(t, h, at, first.ID, j.ID)

		// The job did not end, so the entry must not say that it did.
		if !slices.ContainsFunc(allEntries(t, h, at), func(e audit.Entry) bool {
			return e.ObjectID == first.ID && e.Reason == "claim ended: "+workspace.ClaimEndedByLostRun
		}) {
			t.Fatalf("%s: no entry of claim %s has the cause %q", stop.name, first.ID, workspace.ClaimEndedByLostRun)
		}

		end()

		if res := runReconcile(t, h, 0); res.Dispatched != 1 {
			t.Fatalf("%s: reconcile after the stop = %+v; want one dispatch", stop.name, res)
		}

		claimOf(t, h, runnerTwo, longRenew, runnerKind(&j))

		if again := liveClaimOf(t, h, at); again.ID == first.ID || again.JobID != string(j.ID) {
			t.Fatalf("%s: claim after the stop = %+v, want a new claim of the job", stop.name, again)
		}
	}
}

func testTakeDeleted(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, tc := range []struct {
		name string
		end  func(a *job.Assignment)
	}{
		{"the runner ends the phase", func(a *job.Assignment) {
			if err := h.Claimer.Finish(t.Context(), a.Claim, job.Outcome{LeaseLost: false, Succeeded: false, Message: "no", ResourcesLeft: nil}); err != nil {
				t.Fatalf("Finish = %v", err)
			}
		}},
		{"another runner takes the phase", func(a *job.Assignment) {
			lapse(t, h, a)
			claimsNothing(t, h, runnerTwo, runnerKind(&a.Job))
		}},
	} {
		at := unitAt(t, h, f, i)
		j := readyApply(t, h, at, "")
		a := claimOf(t, h, runnerOne, longRenew, runnerKind(&j))
		held := liveClaimOf(t, h, at)

		if err := h.Domain.RemoveUnit(t.Context(), at.fence, at.unit); err != nil {
			t.Fatalf("%s: RemoveUnit = %v", tc.name, err)
		}

		tc.end(a)

		if got := jobOf(t, h, j.ID); got.State != job.StateFailed {
			t.Fatalf("%s: job = %s, reason %q; want failed", tc.name, got.State, got.Reason)
		}

		// The entry names the workspace as it was before the delete.
		wantClaimEnded(t, h, at, held.ID, j.ID)
	}
}

func testSweepDeleted(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	c, e := wrapperClaim(f)
	c.StartedAt = c.StartedAt.Add(-time.Hour)
	c.LeaseEndsAt = c.StartedAt.Add(time.Minute)
	insertClaim(t, h, f, c, e)

	if err := h.Domain.RemoveUnit(t.Context(), f.fence, f.unit); err != nil {
		t.Fatalf("RemoveUnit = %v", err)
	}

	n, err := h.Claims.ExpireClaims(t.Context(), f.fence, c.LeaseEndsAt.Add(time.Minute), 1)
	if err != nil || n != 1 {
		t.Fatalf("ExpireClaims after the delete = %d, %v; want 1", n, err)
	}

	wantClaimEnded(t, h, f, c.ID, "")
}

func testTakeStack(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "pulumi", "web/prod")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	at := fixture{fence: f.fence, unit: unit}
	j := readyApply(t, h, at, "")

	if a := claimOf(t, h, runnerOne, longRenew, runnerKind(&j)); a.Job.ID != j.ID {
		t.Fatalf("claim of the stack = job %s, want %s", a.Job.ID, j.ID)
	}

	if list := claimsOf(t, h, at); len(list) != 0 {
		t.Fatalf("claims of a stack = %+v, want none", list)
	}
}

func testTakeAuditFails(t *testing.T, h Harness) {
	t.Helper()

	if h.FailAudit == nil {
		t.Skip("the harness cannot make the audit append fail")
	}

	f := setUp(t, h)
	j := readyApply(t, h, f, "")
	h.FailAudit(t)

	if a, err := h.Claimer.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&j))); err == nil {
		t.Fatalf("Claim with a failed audit append = job %s, want an error", a.Job.ID)
	}

	assertState(t, h, j.ID, job.StateDispatched)

	if list := claimsOf(t, h, f); len(list) != 0 {
		t.Fatalf("claims after a failed audit append = %+v, want none", list)
	}
}

// errTakeRaceLost stops the claim of the wrapper that finds a live claim.
var errTakeRaceLost = errors.New("another claim is live")

func testTakeRace(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	const rounds = 8

	for i := range rounds {
		at := unitAt(t, h, f, i)
		j := readyApply(t, h, at, "")
		c, e := wrapperClaim(at)
		c.ID += strconv.Itoa(i)
		e.ObjectID = c.ID

		var (
			wg      sync.WaitGroup
			wrapErr error
			takeErr error
		)

		wg.Go(func() {
			wrapErr = h.Claims.WithClaims(t.Context(), c.WorkspaceID, at.fence, func(tx workspace.ClaimTx) error {
				list, err := tx.Claims(t.Context())
				if err != nil {
					return err
				}

				if len(list) != 0 {
					return errTakeRaceLost
				}

				return tx.Insert(t.Context(), c, e)
			})
		})
		wg.Go(func() {
			_, takeErr = h.Claimer.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&j)))
		})
		wg.Wait()

		live := liveClaimOf(t, h, at)
		took := takeErr == nil && errors.Is(wrapErr, errTakeRaceLost) && live.JobID == string(j.ID)
		lost := errors.Is(takeErr, durable.ErrNoWork) && wrapErr == nil && live.ID == c.ID

		if !took && !lost {
			t.Fatalf("round %d: take = %v, wrapper = %v, live claim %+v; want one winner", i, takeErr, wrapErr, live)
		}
	}
}
