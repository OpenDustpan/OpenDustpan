package dustpan_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// runningApplyName is how an answer names the job of storeRunningApply.
const runningApplyName = "job job-wiring-1 of opentofu:acme/network (phase apply)"

// storeRunningApply stores a job in st whose apply phase runs under a live
// claim. It returns the function that stores the end of the job.
func storeRunningApply(t *testing.T, st *sqlite.Store, ns namespace.Namespace) func() {
	t.Helper()

	at := time.UnixMilli(1_700_000_000_000).UTC()

	var space workspace.Workspace

	space.ID, space.NamespaceID, space.CreatedAt, space.UpdatedAt = "ws-wiring-1", ns.ID, at, at
	space.LastRelease, space.Revision = workspace.NoRelease(), 1
	space.Ref = workspace.Ref{Namespace: ns.Name, Name: "network"}

	if err := st.CreateWorkspace(t.Context(), space, ns.Fence()); err != nil {
		t.Fatalf("create the workspace: %v", err)
	}

	j := applyJobOfWiring(t, "job-wiring-1")
	j.Phases, j.Spec.Steps = j.Phases[1:], j.Spec.Steps[1:]

	start := &durable.StartRequest{
		Key: job.PhaseKey(j.ID, 0), Kind: job.RunnerKind("ci"), Version: 1, Input: nil,
	}

	stored, _, err := st.Jobs().Create(t.Context(), j, start, ns.Fence(), nil)
	if err != nil {
		t.Fatalf("store the job: %v", err)
	}

	_, err = st.DurableOperationsPort().Claim(t.Context(), durable.ClaimRequest{
		Owner: "runner-1", Kinds: []durable.Kind{job.RunnerKind("ci")}, MaxVersions: nil, Lease: time.Hour,
		TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("claim the phase: %v", err)
	}

	step := func(event job.Event) {
		t.Helper()

		var c job.Change

		c.Job, c.Version, c.Event = stored.ID, stored.Version, event
		if event == job.EventClaim {
			c.Executor = "runner-1"
		}

		next, applyErr := st.Jobs().Apply(t.Context(), c, ns.Fence(), nil)
		if applyErr != nil {
			t.Fatalf("%s: %v", event, applyErr)
		}

		stored = next
	}

	step(job.EventClaim)

	return func() {
		t.Helper()
		step(job.EventLastPhaseDone)
	}
}

// TestAuditChainChangeWaitsForARunningJob proves that the change of the audit
// chain setting follows the rule of the enter: a start does not enter
// maintenance mode while an apply runs, an approval answers 409 and names the
// job, and an approval after the end of the job goes on.
func TestAuditChainChangeWaitsForARunningJob(t *testing.T) {
	t.Parallel()

	st := openChainStore(t)
	acme := createChainNamespace(t, st)
	appendChainEntry(t, st, acme, "req-1")
	end := storeRunningApply(t, st, acme)

	off := runChainServer(t, st, audit.ChainOff, dustpan.WithJobStore(st.Jobs()))
	waitForRecord(t, st, func(rec audit.ChainRecord) bool { return rec.Pending })

	status, body := off.do(t, http.MethodPost, "/api/dustpan/v1/audit/chain")
	if status != http.StatusConflict || !strings.Contains(body, runningApplyName) {
		t.Fatalf("approval while an apply runs = %d %s, want 409 that names the job", status, body)
	}

	wantMaintenance(t, st, maintenance.StateNormal)

	status, body = off.do(t, http.MethodPost, "/api/dustpan/v1/maintenance/enter")
	if status != http.StatusConflict || !strings.Contains(body, runningApplyName) {
		t.Fatalf("enter while an apply runs = %d %s, want 409 that names the job", status, body)
	}

	wantMaintenance(t, st, maintenance.StateNormal)
	end()
	approveAndWait(t, st, off, audit.ChainStateOff)
}
