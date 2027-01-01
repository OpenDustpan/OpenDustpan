package workspacetest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimplan"
	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Values of the strict cases.
const (
	otherWaitValue = "other"
	// claimDataJob is the job whose plan reads a data source, and claimBlindJob
	// the job whose plan the server cannot read.
	claimDataJob  = "job-data"
	claimBlindJob = "job-blind"
	// claimNextVersion is a state version after the base.
	claimNextVersion = "sv-acme-next"
)

// strictPlans answers for each job with the plan that its name asks for. It
// answers for claimDataJob with a data source and for claimBlindJob with an
// error. Every other job has a plan of managed resources.
type strictPlans struct{}

func (strictPlans) ReadClaimPlan(
	ctx context.Context, ns namespace.Name, ws workspace.ID, jobID string,
) (string, bool, error) {
	plan, data, err := claimplantest.Managed.ReadClaimPlan(ctx, ns, ws, jobID)

	switch jobID {
	case claimDataJob:
		data = true
	case claimBlindJob:
		return "", false, claimplan.ErrUnproven
	default:
	}

	return plan, data, err
}

// strictCases lists the conformance cases of the claims that take turns.
func strictCases() []struct {
	name string
	run  func(t *testing.T, w *claimWorld)
} {
	return []struct {
		name string
		run  func(t *testing.T, w *claimWorld)
	}{
		{"TestStrictWaitStore", strictWaitStore},
		{"TestStrictWaitStoreNoBackfill", strictWaitNoBackfill},
		{"TestStrictWaitConcurrentReplay", strictWaitConcurrentReplay},
		{"strict claim: refused behind an accepted claim", strictBehindAccepted},
		{"strict claim: every other claim is refused behind it", strictHolder},
		{"strict claim: a shared address comes before the case", strictSharedAddress},
		{"strict claim: the base is the current version", strictBase},
		{"strict claim: parallel registrations accept one", strictParallel},
		{"strict claim: hostile records", strictHostileRecords},
		{"new plan: the claim of the older plan ends", newPlanEndsOldClaim},
		{"new plan: the old claim ends also when the new one is refused", newPlanRefusedEndsOldClaim},
		{"a plan that changed keeps the claim of its job", changedPlanKeepsClaim},
		{"a plan of another namespace keeps the claim", foreignPlanKeepsClaim},
		{"new plan: only an accepted claim of a job ends", endSupersededHostile},
	}
}

// useStrictPlans makes the registry of the world read strictPlans, and makes
// the base of acme the current state version.
func (w *claimWorld) useStrictPlans(t *testing.T) {
	t.Helper()

	r, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: w.backend, Versions: w.backend, Deleted: w.backend, Manual: nil, Plans: strictPlans{},
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         w.backend, Clock: nil, Now: w.now, Lease: 0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	w.registry = r

	base, err := w.backend.GetWorkspaceStateVersion(t.Context(), w.acme.Namespace, w.wsAcme, w.baseAcme)
	if err != nil {
		t.Fatalf("read the base: %v", err)
	}

	w.makeCurrent(t, base)
}

// makeCurrent finalizes the pending version sv under the lock that declared it.
func (w *claimWorld) makeCurrent(t *testing.T, sv workspace.StateVersion) {
	t.Helper()

	w.setSeedLock(t, seedHeldLock())

	sv.Status = workspace.StatusFinalized
	sv.FinalizedAt = claimNow()
	sv.ClientEncrypted = workspace.ClientEncryptedNo
	sv.Content = blob.Key("state/" + sv.ID.String())
	sv.Upload = token.Digest{}

	if _, err := w.backend.RecordUploadAttempt(t.Context(), sv.ID, sv.Content, w.acme); err != nil {
		t.Fatalf("record the upload of %s: %v", sv.ID, err)
	}

	if err := w.backend.FinalizeStateVersion(t.Context(), sv, w.acme); err != nil {
		t.Fatalf("finalize %s: %v", sv.ID, err)
	}

	w.setSeedLock(t, workspace.Lock{TokenID: "", JobID: "", LockedAt: time.Time{}, ID: "", Holder: "", Reason: ""})
}

// seedHeldLock returns the lock of the seed.
func seedHeldLock() workspace.Lock {
	return workspace.Lock{
		TokenID: "", JobID: "", LockedAt: claimNow(), ID: seedLockID, Holder: seedHolder, Reason: seedHolder,
	}
}

// setSeedLock stores lock on the acme workspace.
func (w *claimWorld) setSeedLock(t *testing.T, lock workspace.Lock) {
	t.Helper()

	ws, err := w.backend.GetWorkspaceByID(t.Context(), w.wsAcme)
	if err != nil {
		t.Fatalf("read the workspace: %v", err)
	}

	ws.Lock = lock
	ws.Revision++

	if err = w.backend.SaveWorkspace(t.Context(), ws, w.acme); err != nil {
		t.Fatalf("save the lock of the seed: %v", err)
	}
}

// wantTurns fails the test unless the claim of job is refused behind blocker
// for the case want, with no address, and the refused claim is stored.
func (w *claimWorld) wantTurns(
	t *testing.T, job string, blocker *workspace.Claim, want workspace.StrictCase, addresses ...string,
) {
	t.Helper()

	overlap := w.refuse(t, job, addresses...)
	if overlap.Blocker != blocker.ID || overlap.Address != "" || overlap.Case != want {
		t.Fatalf("refusal of %s = %+v, want blocker %s and case %s", job, overlap, blocker.ID, want)
	}

	list := w.list(t, w.wsAcme)

	stored := list[len(list)-1]
	if stored.ID != overlap.Refused.ID || stored.RefusalCase != want || stored.OverlapAddress != "" ||
		stored.BlockerID != blocker.ID || stored.PlanID != overlap.Refused.PlanID {
		t.Fatalf("stored refusal = %+v, want blocker %s and case %s", stored, blocker.ID, want)
	}

	w.wantRefusalCaseAudit(t, &stored)

	// A retry gets the same refusal and stores nothing.
	if again := w.refuse(t, job, addresses...); again.Refused.ID != stored.ID || again.Case != want {
		t.Fatalf("retry of %s = %+v, want the stored refusal %s", job, again, stored.ID)
	}
}

// wantRefusalCaseAudit fails the test unless the one entry of the refused
// claim names the blocker and the case.
func (w *claimWorld) wantRefusalCaseAudit(t *testing.T, refused *workspace.Claim) {
	t.Helper()

	entries := w.entriesOf(t, refused.ID)
	if len(entries) != 1 {
		t.Fatalf("refused claim has %d audit entries, want 1", len(entries))
	}

	got := map[string]any{}
	for _, c := range entries[0].Changes {
		got[c.Key] = c.New
	}

	if got["blockerId"] != refused.BlockerID || got["refusalCase"] != string(refused.RefusalCase) ||
		got["state"] != string(workspace.ClaimRefused) || got["strictCase"] != string(refused.StrictCase) {
		t.Fatalf("refusal entry has the changes %v, want the blocker and the case", got)
	}
}

func strictBehindAccepted(t *testing.T, w *claimWorld) {
	t.Helper()

	w.useStrictPlans(t)

	first := w.register(t, claimJob1, "aws_instance.a")
	if first.StrictCase != workspace.StrictNone || first.PlanID != claimplantest.ManagedID(claimJob1) {
		t.Fatalf("claim of a managed plan = %+v, want no case and its plan", first)
	}

	w.wantTurns(t, claimDataJob, &first, workspace.StrictDataSource, "aws_instance.b")
	w.wantTurns(t, claimBlindJob, &first, workspace.StrictDataSourceUnproven, "aws_instance.c")

	// The end of the first claim frees the workspace for a new job.
	_, err := w.registry.ReleaseByJob(t.Context(), w.acme, claimJob1, workspace.ClaimEndedByJob, w.now())
	if err != nil {
		t.Fatalf("release: %v", err)
	}

	w.register(t, claimJob2, "aws_instance.b")
}

func strictHolder(t *testing.T, w *claimWorld) {
	t.Helper()

	w.useStrictPlans(t)

	held := w.register(t, claimDataJob, "aws_instance.a")
	if held.StrictCase != workspace.StrictDataSource || held.PlanID != claimplantest.ManagedID(claimDataJob) {
		t.Fatalf("claim of a data source plan = %+v, want the case and the plan", held)
	}

	w.wantAcceptCaseAudit(t, &held)

	if list := w.list(t, w.wsAcme); list[0].StrictCase != held.StrictCase || list[0].PlanID != held.PlanID {
		t.Fatalf("stored claim = %+v, want the case and the plan of %+v", list[0], held)
	}

	w.wantTurns(t, claimJob2, &held, workspace.StrictDataSource, "aws_instance.b")
	w.wantTurns(t, claimBlindJob, &held, workspace.StrictDataSourceUnproven, "aws_instance.c")

	// The local wrapper waits too. It has no job, so nothing is stored.
	_, err := w.registry.Register(t.Context(), w.request("", "aws_instance.d"), w.acme)
	if !errors.Is(err, workspace.ErrClaimOverlap) {
		t.Fatalf("wrapper claim behind a strict claim = %v, want ErrClaimOverlap", err)
	}

	w.wantAccepted(t, w.wsAcme, 1)
}

func strictSharedAddress(t *testing.T, w *claimWorld) {
	t.Helper()

	w.useStrictPlans(t)

	const shared = "aws_instance.a"

	first := w.register(t, claimJob1, shared)

	overlap := w.refuse(t, claimDataJob, shared)
	if overlap.Blocker != first.ID || overlap.Address != shared || overlap.Case != workspace.StrictNone {
		t.Fatalf("refusal = %+v, want the address %s and no case", overlap, shared)
	}
}

func strictBase(t *testing.T, w *claimWorld) {
	t.Helper()

	w.useStrictPlans(t)

	base, err := w.backend.GetWorkspaceStateVersion(t.Context(), w.acme.Namespace, w.wsAcme, w.baseAcme)
	if err != nil {
		t.Fatalf("read the base: %v", err)
	}

	next := base
	next.ID = claimNextVersion
	next.Status = workspace.StatusPending
	next.FinalizedAt = time.Time{}
	next.Content = ""
	next.Serial++
	next.Origin = identity.StateOrigin{Job: "", Commit: ""}

	w.setSeedLock(t, seedHeldLock())

	err = w.backend.CreateStateVersion(t.Context(), next, w.acme, workspace.DefaultMaxPendingVersions)
	if err != nil {
		t.Fatalf("create the next version: %v", err)
	}

	w.makeCurrent(t, next)

	// No touch names an address of the claim, so only the rule of the strict
	// base refuses it.
	_, err = w.registry.Register(t.Context(), w.request(claimDataJob, "aws_instance.a"), w.acme)

	touched, _ := errors.AsType[*workspace.TouchedBaseError](err)
	if touched == nil || touched.Version != claimNextVersion {
		t.Fatalf("strict claim on an old base = %v, want a stale base that names %s", err, claimNextVersion)
	}

	w.wantCount(t, w.wsAcme, 0)

	// The same base is good for a claim that is compared by its addresses.
	w.register(t, claimJob1, "aws_instance.a")
}

func strictParallel(t *testing.T, w *claimWorld) {
	t.Helper()

	w.useStrictPlans(t)

	jobs := []string{claimDataJob, claimBlindJob}
	errs := make([]error, len(jobs))

	var wg sync.WaitGroup

	for i, job := range jobs {
		wg.Go(func() {
			_, errs[i] = w.registry.Register(t.Context(), w.request(job, "aws_instance."+job), w.acme)
		})
	}

	wg.Wait()

	accepted := 0

	for i, err := range errs {
		switch {
		case err == nil:
			accepted++
		case !errors.Is(err, workspace.ErrClaimOverlap):
			t.Fatalf("register %s = %v, want accepted or refused", jobs[i], err)
		default:
		}
	}

	if accepted != 1 {
		t.Fatalf("%d strict claims accepted, want 1", accepted)
	}

	w.wantAccepted(t, w.wsAcme, 1)
}

// strictHostileRecords inserts records straight into the store whose case, plan
// and refusal do not agree.
func strictHostileRecords(t *testing.T, w *claimWorld) {
	t.Helper()

	refused := func(c *workspace.Claim) { c.State, c.BlockerID = workspace.ClaimRefused, claimBlocker }
	noJob := func(c *workspace.Claim) {
		c.JobID, c.PlanID, c.LeaseEndsAt = "", "", claimNow().Add(workspace.ClaimLease)
	}

	cases := map[string]func(c *workspace.Claim){
		"unknown strict case":                       func(c *workspace.Claim) { c.StrictCase = otherWaitValue },
		"unknown refusal case":                      func(c *workspace.Claim) { refused(c); c.RefusalCase = otherWaitValue },
		"a claim of a job with no plan and no case": func(c *workspace.Claim) { c.PlanID = "" },
		"a data source claim with no plan": func(c *workspace.Claim) {
			c.PlanID, c.StrictCase = "", workspace.StrictDataSource
		},
		"a strict claim with no job": func(c *workspace.Claim) {
			noJob(c)
			c.StrictCase = workspace.StrictDataSourceUnproven
		},
		"a plan with no job": func(c *workspace.Claim) { noJob(c); c.PlanID = "pln-1" },
		"a refusal case on an accepted claim": func(c *workspace.Claim) {
			c.RefusalCase = workspace.StrictDataSource
		},
		"a refusal for an address and a case": func(c *workspace.Claim) {
			refused(c)
			c.OverlapAddress, c.RefusalCase = "a", workspace.StrictDataSource
		},
		"a refusal for nothing": refused,
	}
	for name, mutate := range cases {
		claim := w.claimRecord("clm-strict")
		mutate(&claim)

		if err := w.insertClaim(t, claim, claimEntry(w.acme)); !errors.Is(err, workspace.ErrClaimInvalid) {
			t.Errorf("%s: insert = %v, want ErrClaimInvalid", name, err)
		}
	}

	w.wantCount(t, w.wsAcme, 0)
}

// wantAcceptCaseAudit fails the test unless the entry of the accepted claim
// names its case.
func (w *claimWorld) wantAcceptCaseAudit(t *testing.T, c *workspace.Claim) {
	t.Helper()

	entries := w.entriesOf(t, c.ID)
	if len(entries) != 1 {
		t.Fatalf("claim has %d audit entries, want 1", len(entries))
	}

	for _, change := range entries[0].Changes {
		if change.Key == "strictCase" && change.New == string(c.StrictCase) {
			return
		}
	}

	t.Fatalf("accept entry has the changes %v, want the case %s", entries[0].Changes, c.StrictCase)
}

// readPlans answers for every job with the plan whose number it holds, or with
// no plan when the number is negative.
type readPlans int

func (n readPlans) ReadClaimPlan(
	_ context.Context, _ namespace.Name, _ workspace.ID, jobID string,
) (string, bool, error) {
	if n < 0 {
		return "", false, claimplan.ErrUnproven
	}

	return claimplantest.PlanID(jobID, int(n)), false, nil
}

// replan stores the two jobs with a second plan as their newest one, and makes the
// registry of the world read a second plan for every job.
func (w *claimWorld) replan(t *testing.T) {
	t.Helper()

	for _, jobID := range []string{claimJob1, claimJob2} {
		w.storePlan(t, jobID, claimplantest.PlanID(jobID, 1))
	}

	w.readPlan(t, 1)
}

// storePlan stores the job jobID on wsAcme with the newest plan planID.
func (w *claimWorld) storePlan(t *testing.T, jobID, planID string) {
	t.Helper()

	w.storePlanOn(t, w.acme, w.wsAcme, jobID, planID)
}

// storePlanOn stores the job jobID on the workspace ws of the namespace of
// fence with the newest plan planID.
func (w *claimWorld) storePlanOn(t *testing.T, fence namespace.Fence, ws workspace.ID, jobID, planID string) {
	t.Helper()

	j := JobWithPlan(t, fence.Namespace, ws, jobID, planID)
	if err := w.backend.CreatePlannedJob(t.Context(), j, fence); err != nil {
		t.Fatalf("create the job %s: %v", jobID, err)
	}
}

// readPlan makes the registry of the world read the plans of n.
func (w *claimWorld) readPlan(t *testing.T, n readPlans) {
	t.Helper()

	r, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: w.backend, Versions: w.backend, Deleted: w.backend, Manual: nil, Plans: n,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         w.backend, Clock: nil, Now: w.now, Lease: 0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	w.registry = r
}

// newPlanRefusedEndsOldClaim proves that the old claim of a job also ends when
// another job holds an address of the new claim. The old plan can never apply.
func newPlanRefusedEndsOldClaim(t *testing.T, w *claimWorld) {
	t.Helper()

	first := w.register(t, claimJob1, "aws_instance.a")
	other := w.register(t, claimJob2, "aws_instance.b")

	w.replan(t)

	if overlap := w.refuse(t, claimJob1, "aws_instance.b"); overlap.Blocker != other.ID {
		t.Fatalf("refusal = %+v, want the blocker %s", overlap, other.ID)
	}

	if got := w.list(t, w.wsAcme)[0]; got.ID != first.ID || got.State != workspace.ClaimEnded {
		t.Fatalf("old claim after the refusal = %+v, want ended", got)
	}

	w.wantEndEntry(t, first.ID, workspace.ClaimEndedByNewPlan, claimJob1)
}

// newPlanEndsOldClaim proves that the claim for a newer plan of a job ends the
// old claim of the job in the same transaction, with an entry of the server, and
// leaves the claim of another job.
func newPlanEndsOldClaim(t *testing.T, w *claimWorld) {
	t.Helper()

	first := w.register(t, claimJob1, "aws_instance.a")
	other := w.register(t, claimJob2, "aws_instance.b")

	w.replan(t)

	second := w.register(t, claimJob1, "aws_instance.a")

	list := w.list(t, w.wsAcme)
	if len(list) != 3 || list[0].State != workspace.ClaimEnded || list[0].EndedAt.IsZero() ||
		list[1].ID != other.ID || list[1].State != workspace.ClaimAccepted || list[2].ID != second.ID ||
		list[2].PlanID != claimplantest.PlanID(claimJob1, 1) {
		t.Fatalf("claims = %+v, want the first ended, and the other and the new one accepted", list)
	}

	w.wantEndEntry(t, first.ID, workspace.ClaimEndedByNewPlan, claimJob1)

	// The new claim holds the address, and the old one stays ended.
	if overlap := w.refuse(t, claimJob2, "aws_instance.a"); overlap.Blocker != second.ID {
		t.Fatalf("refusal = %+v, want the blocker %s", overlap, second.ID)
	}

	if got := w.list(t, w.wsAcme)[0]; got.State != workspace.ClaimEnded {
		t.Fatalf("old claim after the refusal = %+v, want ended", got)
	}
}

// changedPlanKeepsClaim proves that a registration whose plan is not the newest
// plan of the job ends and stores nothing: a call that read the plan before the
// job planned again, a call of a job that is planning again, and a call for a
// job that the store does not hold. The claim can be the one of an apply that
// runs.
func changedPlanKeepsClaim(t *testing.T, w *claimWorld) {
	t.Helper()

	first := w.register(t, claimJob1, "aws_instance.a")

	wantKept := func(name string, n readPlans) {
		t.Helper()

		w.readPlan(t, n)

		_, err := w.registry.Register(t.Context(), w.request(claimJob1, "aws_instance.a"), w.acme)
		if !errors.Is(err, workspace.ErrClaimPlanChanged) {
			t.Fatalf("%s: register = %v, want ErrClaimPlanChanged", name, err)
		}

		list := w.list(t, w.wsAcme)
		if len(list) != 1 || list[0].ID != first.ID || list[0].State != workspace.ClaimAccepted {
			t.Fatalf("%s: claims = %+v, want the first claim alone", name, list)
		}
	}

	wantKept("a job that the store does not hold", 1)

	w.storePlan(t, claimJob1, first.PlanID)
	wantKept("a plan that is not the newest", 1)
	wantKept("no newest plan", -1)
}

// foreignPlanKeepsClaim proves that the plan of a job of another namespace ends
// no claim, although the job has the ID that the claim names.
func foreignPlanKeepsClaim(t *testing.T, w *claimWorld) {
	t.Helper()

	w.register(t, claimJob1, "aws_instance.a")
	w.storePlanOn(t, w.other, w.wsOther, claimJob1, claimplantest.PlanID(claimJob1, 1))
	w.readPlan(t, 1)

	_, err := w.registry.Register(t.Context(), w.request(claimJob1, "aws_instance.a"), w.acme)
	if !errors.Is(err, workspace.ErrClaimPlanChanged) {
		t.Fatalf("register = %v, want ErrClaimPlanChanged", err)
	}

	w.wantAccepted(t, w.wsAcme, 1)
}

// endSupersededHostile ends claims that the method must not end.
func endSupersededHostile(t *testing.T, w *claimWorld) {
	t.Helper()

	wrapper, err := w.registry.Register(t.Context(), w.request("", "aws_instance.w"), w.acme)
	if err != nil {
		t.Fatalf("register the wrapper claim: %v", err)
	}

	foreign, err := w.registry.Register(t.Context(), w.otherRequest(claimJob1, "aws_instance.a"), w.other)
	if err != nil {
		t.Fatalf("register on the other namespace: %v", err)
	}

	for name, id := range map[string]string{
		"no claim": "clm-none", "a wrapper claim": wrapper.ID, "a claim of another workspace": foreign.ID,
	} {
		err := w.backend.WithClaims(t.Context(), w.wsAcme, w.acme, func(tx workspace.ClaimTx) error {
			return tx.EndSuperseded(t.Context(), id, claimplantest.PlanID(claimJob1, 1), w.now())
		})
		if !errors.Is(err, workspace.ErrClaimNotFound) {
			t.Errorf("%s: end = %v, want ErrClaimNotFound", name, err)
		}
	}

	w.wantAccepted(t, w.wsAcme, 1)

	// The store itself refuses an empty plan, also for a job with no plan.
	held := w.register(t, claimJob2, "aws_instance.held")
	w.storePlan(t, claimJob2, "")

	for name, plan := range map[string]string{"no plan": "", "an unknown plan": "pln-unknown"} {
		err := w.backend.WithClaims(t.Context(), w.wsAcme, w.acme, func(tx workspace.ClaimTx) error {
			return tx.EndSuperseded(t.Context(), held.ID, plan, w.now())
		})
		if !errors.Is(err, workspace.ErrClaimPlanChanged) {
			t.Errorf("%s: end = %v, want ErrClaimPlanChanged", name, err)
		}
	}

	list := w.list(t, w.wsAcme)
	if got := list[len(list)-1]; got.ID != held.ID || got.State != workspace.ClaimAccepted {
		t.Fatalf("claim after the refused ends = %+v, want %s accepted", got, held.ID)
	}
}

// SeedClaimWait commits two refusals in reverse job order at one instant.
func SeedClaimWait(t *testing.T, b ClaimBackend) (workspace.ID, namespace.Fence, workspace.ClaimWait) {
	t.Helper()
	w := newClaimWorld(t, b)
	head := seedWaits(t, w)
	return w.wsAcme, w.acme, head
}

func seedWaits(t *testing.T, w *claimWorld) workspace.ClaimWait {
	t.Helper()
	w.useStrictPlans(t)
	held := w.register(t, claimDataJob, "aws_instance.a")
	first := w.refuse(t, claimJob2, "aws_instance.b").Refused
	second := w.refuse(t, claimJob1, "aws_instance.a").Refused
	again := w.refuse(
		t,
		claimJob2,
		"aws_instance.b",
	).Refused
	if again.ID != first.ID ||
		len(w.entriesOf(t, first.ID)) != 1 {
		t.Fatal("refusal replay changed identity or audit")
	}
	var before [2]workspace.ClaimWait
	err := w.backend.WithClaims(t.Context(), w.wsAcme, w.acme, func(tx workspace.ClaimTx) error {
		rows, err := tx.Waits(t.Context())
		if err != nil {
			return err
		}
		if len(rows) != 2 || rows[0].ClaimID != first.ID || rows[1].ClaimID != second.ID ||
			rows[0].HolderID != held.ID ||
			rows[0].Seq != 1 ||
			rows[1].Seq != 2 {
			t.Fatal("wrong FIFO order")
		}
		copy(before[:], rows)
		return tx.InsertWait(t.Context(), rows[0])
	})
	if err != nil {
		t.Fatal(err)
	}
	checkWaitReplay(t, w, before[:])
	return before[0]
}

func checkWaitReplay(t *testing.T, w *claimWorld, before []workspace.ClaimWait) {
	t.Helper()
	ctx := t.Context()
	err := w.backend.WithClaims(ctx, w.wsAcme, w.acme, func(tx workspace.ClaimTx) error {
		after, err := tx.Waits(ctx)
		if err != nil {
			return err
		}
		if !slices.Equal(after, before) {
			t.Fatal("replaying the first wait changed the committed queue")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

var errWaitRollback = errors.New("rollback wait")

// strictWaitConcurrentReplay starts two copies of each request against
// one holder. Either job may get the first position, but each gets only one.
func strictWaitConcurrentReplay(t *testing.T, w *claimWorld) {
	t.Helper()
	w.useStrictPlans(t)
	held := w.register(t, claimDataJob, "aws_instance.a")
	jobs := []string{claimJob1, claimJob2, claimJob1, claimJob2}
	errs := make([]error, len(jobs))
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(len(jobs))
	for i, id := range jobs {
		done.Go(func() {
			req := w.request(id, "aws_instance.b")
			ready.Done()
			<-start
			_, errs[i] = w.registry.Register(t.Context(), req, w.acme)
		})
	}
	ready.Wait()
	close(start)
	done.Wait()

	ids := map[string]string{}
	for i, err := range errs {
		overlap, _ := errors.AsType[*workspace.OverlapError](err)
		if overlap == nil || overlap.Blocker != held.ID || overlap.Refused.JobID != jobs[i] ||
			overlap.Refused.ID == "" {
			t.Fatalf("request %d = %v, want the stored refusal", i, err)
		}
		if prev := ids[jobs[i]]; prev != "" && prev != overlap.Refused.ID {
			t.Fatal("a replay created a second refusal")
		}
		ids[jobs[i]] = overlap.Refused.ID
	}
	w.wantCount(t, w.wsAcme, 1+len(ids))
	for _, id := range ids {
		if len(w.entriesOf(t, id)) != 1 {
			t.Fatal("want one audit entry per refusal")
		}
	}
	checkConcurrentWaits(t, w, ids)
}

func checkConcurrentWaits(t *testing.T, w *claimWorld, ids map[string]string) {
	t.Helper()
	var rows []workspace.ClaimWait
	err := w.backend.WithClaims(t.Context(), w.wsAcme, w.acme, func(tx workspace.ClaimTx) error {
		var err error
		rows, err = tx.Waits(t.Context())
		return err
	})
	if err != nil || len(rows) != len(ids) {
		t.Fatalf("queue = %d rows, %v, want one row per job", len(rows), err)
	}
	for i := range rows {
		row := &rows[i]
		if row.Seq != int64(i+1) || row.ClaimID == "" || row.ClaimID != ids[row.JobID] {
			t.Fatalf("wrong job or sequence at position %d", i+1)
		}
		delete(ids, row.JobID)
	}
}

// A refusal from before the queue existed cannot take a position now,
// even when its holder is still live and all fields match.
func strictWaitNoBackfill(t *testing.T, w *claimWorld) {
	t.Helper()
	head := seedWaits(t, w)
	c := w.refuse(t, claimJob2, "aws_instance.b").Refused
	c.ID, c.JobID, c.PlanID = "clm-older", "job-older", claimplantest.ManagedID("job-older")
	row := head
	row.Seq, row.ClaimID, row.JobID, row.PlanID = 3, c.ID, c.JobID, c.PlanID
	ctx := t.Context()
	err := w.backend.WithClaims(ctx, w.wsAcme, w.acme, func(tx workspace.ClaimTx) error {
		return tx.Insert(ctx, c, claimEntry(w.acme))
	})
	if err != nil {
		t.Fatal(err)
	}
	err = w.backend.WithClaims(ctx, w.wsAcme, w.acme, func(tx workspace.ClaimTx) error {
		return tx.InsertWait(ctx, row)
	})
	if !errors.Is(err, workspace.ErrInvalidWait) {
		t.Fatalf("backfill: %v, want invalid-wait", err)
	}
}

func strictWaitStore(t *testing.T, w *claimWorld) {
	t.Helper()
	head := seedWaits(t, w)
	req := w.request(claimJob2, "aws_instance.b")
	req.Trigger = otherWaitValue
	if _, err := w.registry.Register(t.Context(), req, w.acme); !errors.Is(err, workspace.ErrInvalidWait) {
		t.Fatalf("changed retry: %v", err)
	}
	c := w.refuse(t, claimJob2, "aws_instance.b").Refused
	c.ID, c.JobID, c.PlanID = "clm-rollback", "job-rollback", claimplantest.ManagedID("job-rollback")
	row := head
	row.Seq, row.ClaimID, row.JobID, row.PlanID = 3, c.ID, c.JobID, c.PlanID

	ctx := t.Context()
	err := w.backend.WithClaims(ctx, w.wsAcme, w.acme, func(tx workspace.ClaimTx) error {
		if err := tx.Insert(ctx, c, claimEntry(w.acme)); err != nil {
			return err
		}
		checkWaitBindings(ctx, t, tx, row)
		if err := tx.InsertWait(ctx, row); err != nil {
			return err
		}
		return errWaitRollback
	})
	if !errors.Is(err, errWaitRollback) {
		t.Fatalf("rollback: %v", err)
	}
	const committedClaims = 3
	w.wantCount(t, w.wsAcme, committedClaims)
	if len(w.entriesOf(t, c.ID)) != 0 {
		t.Fatal("audit survived rollback")
	}
	err = w.backend.WithClaims(ctx, w.wsAcme, w.acme, func(tx workspace.ClaimTx) error {
		rows, readErr := tx.Waits(ctx)
		if readErr != nil {
			return readErr
		}
		if len(rows) != 2 || rows[0] != head {
			t.Fatal("wait survived rollback")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func checkWaitBindings(ctx context.Context, t *testing.T, tx workspace.ClaimTx, row workspace.ClaimWait) {
	t.Helper()
	for name, change := range map[string]func(*workspace.ClaimWait){
		"owner":       func(r *workspace.ClaimWait) { r.Principal = otherWaitValue },
		"trigger":     func(r *workspace.ClaimWait) { r.Trigger = otherWaitValue },
		"namespace":   func(r *workspace.ClaimWait) { r.NamespaceID = otherWaitValue },
		"workspace":   func(r *workspace.ClaimWait) { r.WorkspaceID = otherWaitValue },
		"position":    func(r *workspace.ClaimWait) { r.Seq++ },
		"claim":       func(r *workspace.ClaimWait) { r.ClaimID = otherWaitValue },
		"job":         func(r *workspace.ClaimWait) { r.JobID = otherWaitValue },
		"plan":        func(r *workspace.ClaimWait) { r.PlanID = otherWaitValue },
		"holder":      func(r *workspace.ClaimWait) { r.HolderID = otherWaitValue },
		"case":        func(r *workspace.ClaimWait) { r.StrictCase = workspace.StrictDataSource },
		"holder case": func(r *workspace.ClaimWait) { r.HolderCase = workspace.StrictNone },
		"successor":   func(r *workspace.ClaimWait) { r.SuccessorID = otherWaitValue },
	} {
		bad := row
		change(&bad)
		if err := tx.InsertWait(ctx, bad); !errors.Is(err, workspace.ErrInvalidWait) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// CheckWaitInsertRollback runs against a store that suppresses the wait insert.
// The refusal and its audit entry must roll back with the missing wait.
func CheckWaitInsertRollback(t *testing.T, b ClaimBackend) {
	t.Helper()

	w := newClaimWorld(t, b)
	w.useStrictPlans(t)
	w.register(t, claimDataJob, "aws_instance.a")
	page := audit.Page{Size: audit.MaxPageSize, Before: 0}
	before, err := w.backend.List(t.Context(), w.acme.Namespace, page)
	if err != nil {
		t.Fatal(err)
	}

	req := w.request(claimJob2, "aws_instance.b")
	if _, err = w.registry.Register(t.Context(), req, w.acme); !errors.Is(err, workspace.ErrInvalidWait) {
		t.Errorf("missing wait: %v, want invalid-wait", err)
	}

	after, err := w.backend.List(t.Context(), w.acme.Namespace, page)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Entries) != len(before.Entries) {
		t.Error("audit entry survived a missing wait")
	}

	w.wantCount(t, w.wsAcme, 1)
}
