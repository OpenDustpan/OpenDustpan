package storetest

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// IdleStackStore reads the effects of the release after the transaction.
type IdleStackStore interface {
	audit.Store
	changehold.UnitReader
}

const (
	idleStackID     = "stk-a"
	releasedJobsKey = "jobs"
)

// IdleStackFixture runs the internal transaction and the lease checks of a checkpoint write.
type IdleStackFixture struct {
	Seed    func(string, ...any)
	Fault   func(bool)
	Commit  func(*changehold.Release) error
	CanSave func(stack.UpdateID, []byte) error
}

// SeedIdleStack leaves a terminal update and a running preview. Both keep
// their lease digests. Neither can save a checkpoint.
func SeedIdleStack(t *testing.T, seed func(string, ...any)) *changehold.Release {
	t.Helper()
	seed(`INSERT INTO namespaces(name,id,primary_installation,failover_version,created_at_ms)
VALUES ('acme','ns-a','eu-west',1,1)`)
	seed(`INSERT INTO stacks(id, namespace, project, name, version, created_at_ms, updated_at_ms)
VALUES ('stk-a','acme','web','prod',1,1,1)`)
	seed(`INSERT INTO inventory(namespace,tool,name,unit_id,display_name,last_changed_ms)
VALUES ('acme','pulumi','web/prod','stk-a','web/prod',1)`)
	seed(strings.NewReplacer("ws-a", idleStackID, "opentofu", "pulumi").Replace(OpenHoldsForRelease))
	seed("UPDATE change_holds SET opened_at_ms = 5, open_code = 'lease-ended' WHERE phase = 3")
	seed(`INSERT INTO updates(stack_id,id,kind,dry_run,status,version,revision,lease_digest,
lease_expires_at_ms,created_at_ms,started_at_ms,ended_at_ms,job_id,job_operation,job_claim,job_fence)
VALUES ('stk-a','up-1','update',false,'failed',1,3,$1,0,1,2,7,'job-a','op-b',8,1),
       ('stk-a','up-2','preview',false,'running',1,2,$1,9999999999999,1,2,0,'','',0,0)`, stackLeaseDigest())
	in := stackReleaseInput(t)
	return &in
}

func stackLeaseDigest() []byte {
	return bytes.Repeat([]byte{1}, digestBytes)
}

// CheckIdleStackCommit checks that a failed audit rolls back every end and
// two concurrent releases can only write one audit entry.
func CheckIdleStackCommit(t *testing.T, s IdleStackStore, f IdleStackFixture) {
	t.Helper()
	in := SeedIdleStack(t, f.Seed)
	f.Seed("UPDATE change_holds SET namespace_id = 'ns-other' WHERE phase = 2")
	if err := f.Commit(in); !errors.Is(err, changehold.ErrChanged) {
		t.Fatalf("release of a hold of another namespace: %v", err)
	}
	f.Seed("UPDATE change_holds SET namespace_id = 'ns-a' WHERE phase = 2")
	in.Fence.FailoverVersion++
	if err := f.Commit(in); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("release under a stale fence: %v", err)
	}
	in.Fence.FailoverVersion--
	f.Seed("UPDATE updates SET status = 'running', ended_at_ms = 0 WHERE id = 'up-1'")
	if err := f.Commit(in); !errors.Is(err, stack.ErrUpdateConflict) {
		t.Fatalf("release with the held job still listed as the writer: %v", err)
	}
	f.Seed("UPDATE updates SET status = 'failed', ended_at_ms = 7 WHERE id = 'up-1'")

	f.Fault(true)
	err := f.Commit(in)
	f.Fault(false)
	if err == nil || !strings.Contains(err.Error(), "injected fault") {
		t.Fatalf("audit append: %v", err)
	}
	const seededHolds = 3
	checkStackReleaseCounts(t, s, seededHolds, 0)
	raceStackRelease(t, in, f.Commit)
	checkStackReleaseCounts(t, s, 0, 1)
	for _, id := range []stack.UpdateID{"up-1", "up-2"} {
		if saveErr := f.CanSave(id, stackLeaseDigest()); !errors.Is(saveErr, stack.ErrWrongUpdateState) {
			t.Fatalf("checkpoint with old lease of %s: %v", id, saveErr)
		}
	}
}

func raceStackRelease(t *testing.T, in *changehold.Release, commit func(*changehold.Release) error) {
	t.Helper()
	start := make(chan struct{})
	const callers = 2
	done := make(chan error, callers)
	for range callers {
		go func() {
			<-start
			done <- commit(in)
		}()
	}
	close(start)
	a, b := <-done, <-done
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, changehold.ErrNone) {
		t.Fatalf("release race = %v, %v, want one success and one empty set", a, b)
	}
}

func checkStackReleaseCounts(t *testing.T, s IdleStackStore, holds, entries int) {
	t.Helper()
	open, err := s.OpenUnitHolds(t.Context(), releaseNS, []string{idleStackID})
	if err != nil || len(open) != holds {
		t.Fatalf("open holds = %v, %v, want %d", open, err, holds)
	}
	page, err := s.List(t.Context(), releaseNS, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil || len(page.Entries) != entries {
		t.Fatalf("audit entries = %d, %v, want %d", len(page.Entries), err, entries)
	}
	for i := range page.Entries {
		checkStackReleaseAudit(t, &page.Entries[i])
	}
	chain, err := s.Check(t.Context(), releaseNS)
	if err != nil || !chain.Valid {
		t.Fatalf("audit chain: %+v, %v", chain, err)
	}
}

func checkStackReleaseAudit(t *testing.T, e *audit.Entry) {
	t.Helper()
	if e.ObjectID != idleStackID || e.FenceVersion != 1 || e.Subject != releaseActor || e.Reason != releaseReason ||
		e.Outcome != audit.OutcomeSuccess || len(e.Changes) != 2 || e.Changes[1].Key != releasedJobsKey || e.Changes[1].New != `["job-a"]` {
		t.Fatalf("wrong release audit entry: %+v", e)
	}
}
