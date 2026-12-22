package workspacetest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimplan"
	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Values of the strict cases.
const (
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
	plan, data, err := claimplantest.Managed{}.ReadClaimPlan(ctx, ns, ws, jobID)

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
		{"strict claim: refused behind an accepted claim", strictBehindAccepted},
		{"strict claim: every other claim is refused behind it", strictHolder},
		{"strict claim: a shared address comes before the case", strictSharedAddress},
		{"strict claim: the base is the current version", strictBase},
		{"strict claim: parallel registrations accept one", strictParallel},
		{"strict claim: hostile records", strictHostileRecords},
	}
}

// useStrictPlans makes the registry of the world read strictPlans, and makes
// the base of acme the current state version.
func (w *claimWorld) useStrictPlans(t *testing.T) {
	t.Helper()

	r, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: w.backend, Versions: w.backend, Deleted: w.backend, Manual: nil, Plans: strictPlans{},
		Store: w.backend, Now: w.now, Lease: 0,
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
		got["state"] != string(workspace.ClaimRefused) {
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
		"unknown strict case":                       func(c *workspace.Claim) { c.StrictCase = "other" },
		"unknown refusal case":                      func(c *workspace.Claim) { refused(c); c.RefusalCase = "other" },
		"a claim of a job with no plan and no case": func(c *workspace.Claim) { c.PlanID = "" },
		"an unproven claim that names a plan": func(c *workspace.Claim) {
			c.StrictCase = workspace.StrictDataSourceUnproven
		},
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
